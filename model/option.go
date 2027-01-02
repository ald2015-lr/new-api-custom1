package model

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/console_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/performance_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"gorm.io/gorm"
)

type Option struct {
	Key   string `json:"key" gorm:"primaryKey"`
	Value string `json:"value"`
}

// PrivilegedSignInReviewOptionKey stores common.PrivilegedSignInReviewRequired.
const PrivilegedSignInReviewOptionKey = "PrivilegedSignInReviewRequired"

// The settings of the addresses recorded for root (common.UserIpRecordEnabled).
const (
	UserIpRecordEnabledOptionKey = "UserIpRecordEnabled"
	UserIpRecordDaysOptionKey    = "UserIpRecordDays"
)

// Payment gateway option keys: the merchant identities, keys, certificates,
// callback and return addresses, prices and amounts of the gateways that the
// Payment Gateway settings section edits. Only root (or an admin root granted
// payment_gateway) reads or writes them through the settings API.
var (
	paymentGatewayOptionKeys        = []string{"PayAddress", "CustomCallbackAddress", "EpayId", "EpayKey", "Price", "MinTopUp", "PayMethods"}
	paymentGatewayOptionKeyPrefixes = []string{"Stripe", "Creem", "Waffo", "payment_setting."}
)

// IsPaymentGatewayOptionKey reports whether key belongs to the payment gateway
// settings.
func IsPaymentGatewayOptionKey(key string) bool {
	if slices.Contains(paymentGatewayOptionKeys, key) {
		return true
	}
	return slices.ContainsFunc(paymentGatewayOptionKeyPrefixes, func(prefix string) bool {
		return strings.HasPrefix(key, prefix)
	})
}

// GetStoredOptionValue reads one option row from the database, bypassing the
// in-memory OptionMap; "" when the row does not exist.
func GetStoredOptionValue(key string) (string, error) {
	var option Option
	err := DB.Where(&Option{Key: key}).Take(&option).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return option.Value, nil
}

// GetStoredOptionValues returns the values that the options have in the
// database; keys without one are missing.
func GetStoredOptionValues(keys ...string) (map[string]string, error) {
	var options []Option
	if err := DB.Where(map[string]any{"key": keys}).Find(&options).Error; err != nil {
		return nil, err
	}
	values := make(map[string]string, len(options))
	for _, option := range options {
		values[option.Key] = option.Value
	}
	return values, nil
}

func AllOption() ([]*Option, error) {
	var options []*Option
	var err error
	err = DB.Find(&options).Error
	return options, err
}

func InitOptionMap() {
	common.OptionMapRWMutex.Lock()
	common.OptionMap = make(map[string]string)

	// 添加原有的系统配置
	common.OptionMap["FileUploadPermission"] = strconv.Itoa(common.FileUploadPermission)
	common.OptionMap["FileDownloadPermission"] = strconv.Itoa(common.FileDownloadPermission)
	common.OptionMap["ImageUploadPermission"] = strconv.Itoa(common.ImageUploadPermission)
	common.OptionMap["ImageDownloadPermission"] = strconv.Itoa(common.ImageDownloadPermission)
	common.OptionMap["PasswordLoginEnabled"] = strconv.FormatBool(common.PasswordLoginEnabled)
	common.OptionMap["PasswordRegisterEnabled"] = strconv.FormatBool(common.PasswordRegisterEnabled)
	common.OptionMap["EmailVerificationEnabled"] = strconv.FormatBool(common.EmailVerificationEnabled)
	common.OptionMap["GitHubOAuthEnabled"] = strconv.FormatBool(common.GitHubOAuthEnabled)
	common.OptionMap["LinuxDOOAuthEnabled"] = strconv.FormatBool(common.LinuxDOOAuthEnabled)
	common.OptionMap["TelegramOAuthEnabled"] = strconv.FormatBool(common.TelegramOAuthEnabled)
	common.OptionMap["WeChatAuthEnabled"] = strconv.FormatBool(common.WeChatAuthEnabled)
	common.OptionMap["TurnstileCheckEnabled"] = strconv.FormatBool(common.TurnstileCheckEnabled)
	common.OptionMap["RegisterEnabled"] = strconv.FormatBool(common.RegisterEnabled)
	// Registration anti-abuse settings.
	common.OptionMap["RegisterCaptchaEnabled"] = strconv.FormatBool(common.RegisterCaptchaEnabled)
	common.OptionMap["EmailQQNumericOnlyEnabled"] = strconv.FormatBool(common.EmailQQNumericOnlyEnabled)
	common.OptionMap["RegisterIPRateLimitEnabled"] = strconv.FormatBool(common.RegisterIPRateLimitEnabled)
	common.OptionMap["RegisterIPRateLimitNum"] = strconv.Itoa(common.RegisterIPRateLimitNum)
	common.OptionMap["RegisterIPRateLimitMinutes"] = strconv.Itoa(common.RegisterIPRateLimitMinutes)
	common.OptionMap["PasswordResetCaptchaEnabled"] = strconv.FormatBool(common.PasswordResetCaptchaEnabled)
	common.OptionMap["PasswordResetEmailLimitEnabled"] = strconv.FormatBool(common.PasswordResetEmailLimitEnabled)
	common.OptionMap["PasswordResetEmailCooldownSeconds"] = strconv.Itoa(common.PasswordResetEmailCooldownSeconds)
	common.OptionMap["PasswordResetEmailDailyMax"] = strconv.Itoa(common.PasswordResetEmailDailyMax)
	common.OptionMap["PasswordResetLinkValidMinutes"] = strconv.Itoa(common.PasswordResetLinkValidMinutes)
	common.OptionMap["LoginCaptchaEnabled"] = strconv.FormatBool(common.LoginCaptchaEnabled)
	common.OptionMap["LoginLockoutEnabled"] = strconv.FormatBool(common.LoginLockoutEnabled)
	common.OptionMap["LoginLockoutMaxFailures"] = strconv.Itoa(common.LoginLockoutMaxFailures)
	common.OptionMap["LoginLockoutMinutes"] = strconv.Itoa(common.LoginLockoutMinutes)
	common.OptionMap["LoginEmailCodeEnabled"] = strconv.FormatBool(common.LoginEmailCodeEnabled)
	common.OptionMap["LoginEmailCodeTrustMinutes"] = strconv.Itoa(common.LoginEmailCodeTrustMinutes)
	common.OptionMap[PrivilegedSignInReviewOptionKey] = strconv.FormatBool(common.PrivilegedSignInReviewRequired)
	// Read at start by InitSessionSecret; the map only shows the saved value.
	common.OptionMap[KeepLoginAcrossRestartOptionKey] = "true"
	common.OptionMap["AutomaticDisableChannelEnabled"] = strconv.FormatBool(common.AutomaticDisableChannelEnabled)
	common.OptionMap["AutomaticEnableChannelEnabled"] = strconv.FormatBool(common.AutomaticEnableChannelEnabled)
	common.OptionMap["LogConsumeEnabled"] = strconv.FormatBool(common.LogConsumeEnabled)
	common.OptionMap["LogResponseModelEnabled"] = strconv.FormatBool(common.LogResponseModelEnabled)
	common.OptionMap[UserIpRecordEnabledOptionKey] = strconv.FormatBool(common.UserIpRecordEnabled)
	common.OptionMap[UserIpRecordDaysOptionKey] = strconv.Itoa(common.UserIpRecordDays)
	common.OptionMap["DisplayInCurrencyEnabled"] = strconv.FormatBool(common.DisplayInCurrencyEnabled)
	common.OptionMap["DisplayTokenStatEnabled"] = strconv.FormatBool(common.DisplayTokenStatEnabled)
	common.OptionMap["DrawingEnabled"] = strconv.FormatBool(common.DrawingEnabled)
	common.OptionMap["TaskEnabled"] = strconv.FormatBool(common.TaskEnabled)
	common.OptionMap["TaskPluginEnabled"] = strconv.FormatBool(constant.TaskPluginEnabled)
	jsplugin.DefaultRegistry.SetEnabled(constant.TaskPluginEnabled)
	common.OptionMap[setting.TaskPluginMarketplaceSourcesKey] = setting.TaskPluginMarketplaceSources2JsonString()
	common.OptionMap[setting.TaskPluginDisabledFactoryKeysKey] = "[]"
	jsplugin.DefaultRegistry.SetDisabledFactoryKeys(nil)
	common.OptionMap["DataExportEnabled"] = strconv.FormatBool(common.DataExportEnabled)
	common.OptionMap["ChannelDisableThreshold"] = strconv.FormatFloat(common.ChannelDisableThreshold, 'f', -1, 64)
	common.OptionMap["EmailDomainRestrictionEnabled"] = strconv.FormatBool(common.EmailDomainRestrictionEnabled)
	common.OptionMap["EmailAliasRestrictionEnabled"] = strconv.FormatBool(common.EmailAliasRestrictionEnabled)
	common.OptionMap["EmailDomainWhitelist"] = strings.Join(common.EmailDomainWhitelist, ",")
	common.OptionMap["SMTPServer"] = ""
	common.OptionMap["EmailProvider"] = "smtp"
	common.OptionMap["ResendApiKey"] = ""
	common.OptionMap["ResendFrom"] = ""
	common.OptionMap["SMTPFrom"] = ""
	common.OptionMap["SMTPPort"] = strconv.Itoa(common.SMTPPort)
	common.OptionMap["SMTPAccount"] = ""
	common.OptionMap["SMTPToken"] = ""
	common.OptionMap["SMTPSSLEnabled"] = strconv.FormatBool(common.SMTPSSLEnabled)
	common.OptionMap["SMTPStartTLSEnabled"] = strconv.FormatBool(common.SMTPStartTLSEnabled)
	common.OptionMap["SMTPInsecureSkipVerify"] = strconv.FormatBool(common.SMTPInsecureSkipVerify)
	common.OptionMap["SMTPForceAuthLogin"] = strconv.FormatBool(common.SMTPForceAuthLogin)
	common.OptionMap["Notice"] = ""
	common.OptionMap["About"] = ""
	common.OptionMap["HomePageContent"] = ""
	common.OptionMap["Footer"] = common.Footer
	common.OptionMap["SystemName"] = common.SystemName
	common.OptionMap["Logo"] = common.Logo
	common.OptionMap["ServerAddress"] = ""
	common.OptionMap["TaskPublicAddress"] = system_setting.TaskPublicAddress
	common.OptionMap["WorkerUrl"] = system_setting.WorkerUrl
	common.OptionMap["WorkerValidKey"] = system_setting.WorkerValidKey
	common.OptionMap["WorkerAllowHttpImageRequestEnabled"] = strconv.FormatBool(system_setting.WorkerAllowHttpImageRequestEnabled)
	common.OptionMap["PayAddress"] = ""
	common.OptionMap["CustomCallbackAddress"] = ""
	common.OptionMap["EpayId"] = ""
	common.OptionMap["EpayKey"] = ""
	common.OptionMap["Price"] = strconv.FormatFloat(operation_setting.Price, 'f', -1, 64)
	common.OptionMap["USDExchangeRate"] = strconv.FormatFloat(operation_setting.USDExchangeRate, 'f', -1, 64)
	common.OptionMap["MinTopUp"] = strconv.Itoa(operation_setting.MinTopUp)
	common.OptionMap["StripeMinTopUp"] = strconv.Itoa(setting.StripeMinTopUp)
	common.OptionMap["StripeApiSecret"] = setting.StripeApiSecret
	common.OptionMap["StripeWebhookSecret"] = setting.StripeWebhookSecret
	common.OptionMap["StripePriceId"] = setting.StripePriceId
	common.OptionMap["StripeUnitPrice"] = strconv.FormatFloat(setting.StripeUnitPrice, 'f', -1, 64)
	common.OptionMap["StripePromotionCodesEnabled"] = strconv.FormatBool(setting.StripePromotionCodesEnabled)
	common.OptionMap["CreemApiKey"] = setting.CreemApiKey
	common.OptionMap["CreemProducts"] = setting.CreemProducts
	common.OptionMap["CreemTestMode"] = strconv.FormatBool(setting.CreemTestMode)
	common.OptionMap["CreemWebhookSecret"] = setting.CreemWebhookSecret
	common.OptionMap["WaffoEnabled"] = strconv.FormatBool(setting.WaffoEnabled)
	common.OptionMap["WaffoApiKey"] = setting.WaffoApiKey
	common.OptionMap["WaffoPrivateKey"] = setting.WaffoPrivateKey
	common.OptionMap["WaffoPublicCert"] = setting.WaffoPublicCert
	common.OptionMap["WaffoSandboxPublicCert"] = setting.WaffoSandboxPublicCert
	common.OptionMap["WaffoSandboxApiKey"] = setting.WaffoSandboxApiKey
	common.OptionMap["WaffoSandboxPrivateKey"] = setting.WaffoSandboxPrivateKey
	common.OptionMap["WaffoSandbox"] = strconv.FormatBool(setting.WaffoSandbox)
	common.OptionMap["WaffoMerchantId"] = setting.WaffoMerchantId
	common.OptionMap["WaffoNotifyUrl"] = setting.WaffoNotifyUrl
	common.OptionMap["WaffoReturnUrl"] = setting.WaffoReturnUrl
	common.OptionMap["WaffoSubscriptionReturnUrl"] = setting.WaffoSubscriptionReturnUrl
	common.OptionMap["WaffoCurrency"] = setting.WaffoCurrency
	common.OptionMap["WaffoUnitPrice"] = strconv.FormatFloat(setting.WaffoUnitPrice, 'f', -1, 64)
	common.OptionMap["WaffoMinTopUp"] = strconv.Itoa(setting.WaffoMinTopUp)
	common.OptionMap["WaffoPayMethods"] = setting.WaffoPayMethods2JsonString()
	common.OptionMap["WaffoPancakeMerchantID"] = setting.WaffoPancakeMerchantID
	common.OptionMap["WaffoPancakePrivateKey"] = setting.WaffoPancakePrivateKey
	common.OptionMap["WaffoPancakeReturnURL"] = setting.WaffoPancakeReturnURL
	common.OptionMap["WaffoPancakeUnitPrice"] = strconv.FormatFloat(setting.WaffoPancakeUnitPrice, 'f', -1, 64)
	common.OptionMap["WaffoPancakeMinTopUp"] = strconv.Itoa(setting.WaffoPancakeMinTopUp)
	common.OptionMap["WaffoPancakeFeePassThrough"] = strconv.FormatBool(setting.WaffoPancakeFeePassThrough)
	common.OptionMap["WaffoPancakeFeeRate"] = strconv.FormatFloat(setting.WaffoPancakeFeeRate, 'f', -1, 64)
	common.OptionMap["WaffoPancakeFeeFixed"] = strconv.FormatFloat(setting.WaffoPancakeFeeFixed, 'f', -1, 64)
	common.OptionMap["WaffoPancakeStoreID"] = setting.WaffoPancakeStoreID
	common.OptionMap["WaffoPancakeProductID"] = setting.WaffoPancakeProductID
	common.OptionMap["TopupGroupRatio"] = common.TopupGroupRatio2JSONString()
	common.OptionMap["Chats"] = setting.Chats2JsonString()
	common.OptionMap["AutoGroups"] = setting.AutoGroups2JsonString()
	common.OptionMap["DefaultUseAutoGroup"] = strconv.FormatBool(setting.DefaultUseAutoGroup)
	common.OptionMap["MaxTokenAutoGroups"] = strconv.Itoa(setting.GetMaxTokenAutoGroups())
	common.OptionMap["PayMethods"] = operation_setting.PayMethods2JsonString()
	common.OptionMap["GitHubClientId"] = ""
	common.OptionMap["GitHubClientSecret"] = ""
	common.OptionMap["TelegramBotToken"] = ""
	common.OptionMap["TelegramBotName"] = ""
	common.OptionMap["WeChatServerAddress"] = ""
	common.OptionMap["WeChatServerToken"] = ""
	common.OptionMap["WeChatAccountQRCodeImageURL"] = ""
	common.OptionMap["TurnstileSiteKey"] = ""
	common.OptionMap["TurnstileSecretKey"] = ""
	common.OptionMap["QuotaForNewUser"] = strconv.Itoa(common.QuotaForNewUser)
	common.OptionMap["QuotaForInviter"] = strconv.Itoa(common.QuotaForInviter)
	common.OptionMap["QuotaForInvitee"] = strconv.Itoa(common.QuotaForInvitee)
	common.OptionMap["InviteRechargeThresholdQuota"] = strconv.Itoa(common.InviteRechargeThresholdQuota)
	common.OptionMap["InviteRewardExpireDays"] = strconv.Itoa(common.InviteRewardExpireDays)
	common.OptionMap["InviteRewardExpireOnlyWhenUnused"] = strconv.FormatBool(common.InviteRewardExpireOnlyWhenUnused)
	inviteCommission := operation_setting.GetInviteCommissionSettings()
	common.OptionMap[operation_setting.InviteCommissionPercentKey] = strconv.FormatFloat(inviteCommission.Percent(), 'f', -1, 64)
	common.OptionMap[operation_setting.InviteCommissionCapQuotaKey] = strconv.FormatInt(inviteCommission.CapQuota, 10)
	common.OptionMap[operation_setting.InviteCommissionCapScopeKey] = inviteCommission.CapScope
	common.OptionMap[operation_setting.InviteCommissionSinceKey] = strconv.FormatInt(inviteCommission.Since, 10)
	common.OptionMap["InviteAbuseBanEnabled"] = strconv.FormatBool(common.InviteAbuseBanEnabled)
	common.OptionMap["InviteAbuseBanThreshold"] = strconv.Itoa(common.InviteAbuseBanThreshold)
	common.OptionMap["InviteAbuseBanMinRedeemQuota"] = strconv.Itoa(common.InviteAbuseBanMinRedeemQuota)
	common.OptionMap["InviteAbuseBanExemptPaidInviter"] = strconv.FormatBool(common.InviteAbuseBanExemptPaidInviter)
	common.OptionMap["QuotaRemindEnabled"] = strconv.FormatBool(common.QuotaRemindEnabled)
	common.OptionMap["QuotaRemindThreshold"] = strconv.Itoa(common.QuotaRemindThreshold)
	common.OptionMap["PreConsumedQuota"] = strconv.Itoa(common.PreConsumedQuota)
	common.OptionMap["ModelRequestRateLimitCount"] = strconv.Itoa(setting.ModelRequestRateLimitCount)
	common.OptionMap["ModelRequestRateLimitDurationMinutes"] = strconv.Itoa(setting.ModelRequestRateLimitDurationMinutes)
	common.OptionMap["ModelRequestRateLimitSuccessCount"] = strconv.Itoa(setting.ModelRequestRateLimitSuccessCount)
	common.OptionMap["ModelRequestRateLimitGroup"] = setting.ModelRequestRateLimitGroup2JSONString()
	common.OptionMap["ModelRequestRateLimitModel"] = setting.ModelRequestRateLimitModel2JSONString()
	common.OptionMap["ModelRatio"] = ratio_setting.ModelRatio2JSONString()
	common.OptionMap["ModelPrice"] = ratio_setting.ModelPrice2JSONString()
	common.OptionMap["CacheRatio"] = ratio_setting.CacheRatio2JSONString()
	common.OptionMap["CreateCacheRatio"] = ratio_setting.CreateCacheRatio2JSONString()
	common.OptionMap["GroupRatio"] = ratio_setting.GroupRatio2JSONString()
	common.OptionMap["GroupGroupRatio"] = ratio_setting.GroupGroupRatio2JSONString()
	common.OptionMap["UserUsableGroups"] = setting.UserUsableGroups2JSONString()
	common.OptionMap["CompletionRatio"] = ratio_setting.CompletionRatio2JSONString()
	common.OptionMap["ImageRatio"] = ratio_setting.ImageRatio2JSONString()
	common.OptionMap["AudioRatio"] = ratio_setting.AudioRatio2JSONString()
	common.OptionMap["AudioCompletionRatio"] = ratio_setting.AudioCompletionRatio2JSONString()
	common.OptionMap["TopUpLink"] = common.TopUpLink
	//common.OptionMap["ChatLink"] = common.ChatLink
	//common.OptionMap["ChatLink2"] = common.ChatLink2
	common.OptionMap["QuotaPerUnit"] = strconv.FormatFloat(common.QuotaPerUnit, 'f', -1, 64)
	common.OptionMap["RetryTimes"] = strconv.Itoa(common.RetryTimes)
	common.OptionMap["DataExportInterval"] = strconv.Itoa(common.DataExportInterval)
	common.OptionMap["DataExportDefaultTime"] = common.DataExportDefaultTime
	common.OptionMap["DefaultCollapseSidebar"] = strconv.FormatBool(common.DefaultCollapseSidebar)
	common.OptionMap["MjNotifyEnabled"] = strconv.FormatBool(setting.MjNotifyEnabled)
	common.OptionMap["MjAccountFilterEnabled"] = strconv.FormatBool(setting.MjAccountFilterEnabled)
	common.OptionMap["MjModeClearEnabled"] = strconv.FormatBool(setting.MjModeClearEnabled)
	common.OptionMap["MjForwardUrlEnabled"] = strconv.FormatBool(setting.MjForwardUrlEnabled)
	common.OptionMap["MjActionCheckSuccessEnabled"] = strconv.FormatBool(setting.MjActionCheckSuccessEnabled)
	common.OptionMap["DemoSiteEnabled"] = strconv.FormatBool(operation_setting.DemoSiteEnabled)
	common.OptionMap["SelfUseModeEnabled"] = strconv.FormatBool(operation_setting.SelfUseModeEnabled)
	common.OptionMap["ModelRequestRateLimitEnabled"] = strconv.FormatBool(setting.ModelRequestRateLimitEnabled)
	common.OptionMap["AutomaticDisableKeywords"] = operation_setting.AutomaticDisableKeywordsToString()
	common.OptionMap["AutomaticDisableStatusCodes"] = operation_setting.AutomaticDisableStatusCodesToString()
	common.OptionMap["AutomaticRetryStatusCodes"] = operation_setting.AutomaticRetryStatusCodesToString()
	common.OptionMap["ExposeRatioEnabled"] = strconv.FormatBool(ratio_setting.IsExposeRatioEnabled())

	// 自动添加所有注册的模型配置
	modelConfigs := config.GlobalConfig.ExportAllConfigs()
	maps.Copy(common.OptionMap, modelConfigs)
	// Loaded into its own snapshot (handleConfigUpdate), not a PaymentSetting field.
	common.OptionMap[operation_setting.TopUpPromotionsOptionKey] = "[]"

	common.OptionMapRWMutex.Unlock()
	if err := LoadOptionsFromDatabase(); err != nil {
		common.SysError(common.LogText("failed to load options from database: %s", err.Error()))
	}
}

// LoadOptionsFromDatabase applies every stored option. A failed read keeps
// the options in memory as they are.
func LoadOptionsFromDatabase() error {
	requestPolicyOptionMutex.Lock()
	defer requestPolicyOptionMutex.Unlock()
	passkeyOptionMutex.Lock()
	defer passkeyOptionMutex.Unlock()
	since := countOptionsInForce()
	options, err := AllOption()
	if err != nil {
		return err
	}
	defer func() {
		if err := refreshRequestPolicySnapshot(); err != nil {
			common.SysError(common.LogText("invalid request policy: %s", err.Error()))
		}
	}()
	passkeyOptions := make(map[string]string)
	for _, option := range options {
		if IsPasskeyDomainOption(option.Key) {
			passkeyOptions[option.Key] = option.Value
			continue
		}
		if err := loadOption(option, since); err != nil {
			common.SysLog(common.LogText("failed to update option map: %s", err.Error()))
		}
	}
	applyPasskeyDomainOptions(passkeyOptions)
	return nil
}

func SyncOptions(frequency int) {
	for {
		time.Sleep(time.Duration(frequency) * time.Second)
		common.SysLog(common.LogText("syncing options from database"))
		if err := LoadOptionsFromDatabase(); err != nil {
			common.SysError(common.LogText("failed to load options from database: %s", err.Error()))
		}
	}
}

// ValidateOptions checks settings that are saved together; saving them does it
// too.
func ValidateOptions(values map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if err := validateOptionValue(key, values[key]); err != nil {
			return err
		}
	}
	if err := operation_setting.ValidateEpaySignOptions(values); err != nil {
		return err
	}
	// While Resend is the active method, a change must keep settings it can
	// send with. Inactive drafts are checked when Resend is turned on.
	settings := make(map[string]string, 3)
	changed := false
	common.OptionMapRWMutex.RLock()
	for _, key := range []string{"EmailProvider", "ResendApiKey", "ResendFrom"} {
		settings[key] = common.OptionMap[key]
		if value, ok := values[key]; ok {
			settings[key], changed = value, true
		}
	}
	common.OptionMapRWMutex.RUnlock()
	if changed && settings["EmailProvider"] == "resend" {
		return common.ValidateResendConfiguration(settings["ResendApiKey"], settings["ResendFrom"])
	}
	return nil
}

func validateOptionValue(key string, value string) error {
	if key == legacyAccessTokenRetireAtKey {
		return errLegacyRetireAtReadOnly
	}
	if err := operation_setting.ValidateQuotaOption(key, value); err != nil {
		return err
	}
	if err := operation_setting.ValidateBonusOption(key, value); err != nil {
		return err
	}
	if err := operation_setting.ValidateRegisterProtectionOption(key, value); err != nil {
		return err
	}
	if err := operation_setting.ValidateModelSquareOption(key, value); err != nil {
		return err
	}
	if key == "WaffoPancakeMerchantID" && value != "" {
		return setting.CheckWaffoPancakeMerchantID(value)
	}
	if key == "EmailProvider" && value != "smtp" && value != "resend" {
		return common.NewMessage("Email sending method must be SMTP or Resend")
	}
	if key == "ResendKeyConfigured" {
		return common.NewMessage("Resend key configuration status is read-only")
	}
	if (key == KeepLoginAcrossRestartOptionKey || key == PrivilegedSignInReviewOptionKey || key == UserIpRecordEnabledOptionKey) && value != "true" && value != "false" {
		return common.NewMessage("Value must be true or false")
	}
	if key == UserIpRecordDaysOptionKey {
		if days, err := strconv.Atoi(value); err != nil || days < 1 || days > common.MaxUserIpRecordDays {
			return common.NewMessage("The days to keep IP addresses must be a whole number between 1 and {{max}}", map[string]any{"max": common.MaxUserIpRecordDays})
		}
	}
	if key == "DataExportInterval" {
		if minutes, err := strconv.Atoi(value); err != nil || minutes < 1 || minutes > maxDataExportIntervalMinutes {
			return common.NewMessage("The refresh interval must be a whole number from 1 to {{max}} minutes", map[string]any{"max": maxDataExportIntervalMinutes})
		}
	}
	if key == KeepLoginAcrossRestartSourceOptionKey {
		return common.NewMessage("The source of the login signing key is read-only")
	}
	if key == operation_setting.ToolPriceOptionKey {
		return operation_setting.ValidateToolPricesJSON(value)
	}
	if key == operation_setting.TopUpPromotionsOptionKey {
		return operation_setting.ValidateTopUpPromotionsOption(value)
	}
	if key == operation_setting.OrderPriceMinutesOptionKey {
		return operation_setting.ValidateOrderPriceMinutes(value)
	}
	if key == billing_setting.NovelAIPricingOptionKey {
		return billing_setting.ValidateNovelAIPricingJSON(value)
	}
	if operation_setting.IsGroupAccessOptionKey(key) {
		return operation_setting.ValidateGroupAccessOption(key, value)
	}
	if operation_setting.IsGroupBillingOptionKey(key) {
		return operation_setting.ValidateGroupBillingOption(key, value)
	}
	if operation_setting.IsEmptyRefundOptionKey(key) {
		return operation_setting.ValidateEmptyRefundOption(key, value)
	}
	if operation_setting.IsFingerprintOptionKey(key) {
		return operation_setting.ValidateFingerprintOption(key, value)
	}
	if operation_setting.IsModelSquareOptionKey(key) {
		return operation_setting.ValidateModelSquareOption(key, value)
	}
	if key == operation_setting.ChannelTestConcurrencyOptionKey {
		return operation_setting.ValidateChannelTestConcurrency(value)
	}
	if key == operation_setting.PingIntervalSecondsOptionKey {
		return operation_setting.ValidatePingIntervalSeconds(value)
	}
	if key == operation_setting.LogMaxRangeDaysOptionKey {
		return operation_setting.ValidateLogMaxRangeDays(value)
	}
	if key == operation_setting.LogRejectTextsOptionKey {
		_, err := operation_setting.NormalizeLogRejectTexts(value)
		return err
	}
	if key == console_setting.BannerContentOptionKey {
		return console_setting.ValidateBannerContent(value)
	}
	if key == operation_setting.SystemTaskRetentionDaysOptionKey {
		return operation_setting.ValidateSystemTaskRetentionDays(value)
	}
	if key == "MaxTokenAutoGroups" {
		return setting.ValidateMaxTokenAutoGroups(value)
	}
	return validateOptionShape(key, value)
}

// validateOptionShape refuses a value that no node could load. Loading it
// empties the setting, or turns a wrong number into 0, and by then it is stored.
func validateOptionShape(key string, value string) error {
	var target any
	switch key {
	case "GroupRatio":
		return ratio_setting.CheckGroupRatio(value)
	case "ModelRequestRateLimitGroup":
		return setting.CheckModelRequestRateLimitGroup(value)
	case "ModelRequestRateLimitModel":
		return setting.CheckModelRequestRateLimitModel(value)
	case "TopupGroupRatio":
		target = new(map[string]float64)
	case "GroupGroupRatio":
		target = new(map[string]map[string]float64)
	case "UserUsableGroups":
		target = new(map[string]string)
	case "group_ratio_setting.group_special_usable_group":
		target = new(map[string]map[string]string)
	case "AutoGroups":
		target = new([]string)
	case "Chats", "PayMethods":
		target = new([]map[string]string)
	case "fetch_setting.allowed_ports":
		var ports system_setting.PortList
		err := common.UnmarshalJsonStr(value, &ports)
		if err == nil {
			_, err = common.ParsePortRanges(ports)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		return nil
	default:
		return nil
	}
	if err := common.UnmarshalJsonStr(value, target); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

func UpdateOption(key string, value string) error {
	if IsRequestPolicyOption(key) {
		return UpdateRequestPolicyOptions(map[string]string{key: value})
	}
	if IsPasskeyDomainOption(key) {
		_, err := UpdatePasskeyDomainOptions(map[string]string{key: value}, false, "")
		return err
	}
	if IsModelPricingOption(key) {
		return UpdateModelPricingOptions(map[string]string{key: value})
	}
	if err := ValidateOptions(map[string]string{key: value}); err != nil {
		return err
	}
	// Save to database first
	if err := storeOptions(map[string]string{key: value}); err != nil {
		return err
	}
	publishOptions(map[string]string{key: value})
	return nil
}

// publishOptions puts saved options in force on this node. They are stored by
// now, so what cannot be put in force is logged and does not make the save
// fail: the checks before the save refuse values that a node cannot load.
func publishOptions(values map[string]string) {
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if err := publishOption(key, values[key]); err != nil {
			common.SysError(common.LogText("failed to update option map: %s", err.Error()))
		}
	}
}

// UpdateOptionsBulk persists multiple key/value pairs in a single database
// transaction, then dispatches them through updateOptionMap in one pass. If
// any DB write fails the whole transaction rolls back and no in-memory state
// is touched — safe for callers that must commit a set of related options
// atomically (e.g. payment gateway binding).
func UpdateOptionsBulk(values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	for key := range values {
		if IsModelPricingOption(key) {
			// They have a transaction of their own (mutateModelPricingOptions).
			return fmt.Errorf("model prices cannot be saved together with other settings: %s", key)
		}
	}
	for key := range values {
		if IsPasskeyDomainOption(key) {
			_, err := UpdatePasskeyDomainOptions(values, false, "")
			return err
		}
	}
	if err := ValidateOptions(values); err != nil {
		return err
	}
	for key := range values {
		if IsRequestPolicyOption(key) {
			requestPolicyOptionMutex.Lock()
			defer requestPolicyOptionMutex.Unlock()
			break
		}
	}
	policySnapshot, err := requestPolicyWith(values)
	if err != nil {
		return err
	}
	if err := storeOptions(values); err != nil {
		return err
	}
	publishOptions(values)
	if policySnapshot != nil {
		requestPolicySnapshot.Store(policySnapshot)
	}
	return nil
}

func updateOptionMap(key string, value string) (err error) {
	if key == retiredThemeOptionKey || key == legacyAccessTokenRetireAtKey {
		common.OptionMapRWMutex.Lock()
		delete(common.OptionMap, key)
		common.OptionMapRWMutex.Unlock()
		return nil
	}
	common.OptionMapRWMutex.Lock()
	defer common.OptionMapRWMutex.Unlock()
	previous := common.OptionMap[key]
	common.OptionMap[key] = value
	if IsModelPricingOption(key) {
		err := applyModelPricingOption(key, value)
		// The periodic reload mostly brings the prices the list has already.
		if value != previous {
			invalidatePricingPrices()
		}
		return err
	}

	if key == operation_setting.AmountOptionsOptionKey && value != previous {
		if _, ignored, _ := operation_setting.ParseAmountList([]byte(value)); len(ignored) > 0 {
			common.SysError(common.LogText("top-up amounts that are not whole numbers are not offered: %s", strings.Join(ignored, ", ")))
		}
	}

	// 检查是否是模型配置 - 使用更规范的方式处理
	if handleConfigUpdate(key, value) {
		return nil // 已由配置系统处理
	}

	// 处理传统配置项...
	if strings.HasSuffix(key, "Permission") {
		intValue, _ := strconv.Atoi(value)
		switch key {
		case "FileUploadPermission":
			common.FileUploadPermission = intValue
		case "FileDownloadPermission":
			common.FileDownloadPermission = intValue
		case "ImageUploadPermission":
			common.ImageUploadPermission = intValue
		case "ImageDownloadPermission":
			common.ImageDownloadPermission = intValue
		}
	}
	if strings.HasSuffix(key, "Enabled") || key == "DefaultCollapseSidebar" || key == "DefaultUseAutoGroup" || key == "SMTPForceAuthLogin" || key == "SMTPInsecureSkipVerify" {
		boolValue := value == "true"
		switch key {
		case "PasswordRegisterEnabled":
			common.PasswordRegisterEnabled = boolValue
		case "PasswordLoginEnabled":
			common.PasswordLoginEnabled = boolValue
		case "EmailVerificationEnabled":
			common.EmailVerificationEnabled = boolValue
		case "GitHubOAuthEnabled":
			common.GitHubOAuthEnabled = boolValue
		case "LinuxDOOAuthEnabled":
			common.LinuxDOOAuthEnabled = boolValue
		case "WeChatAuthEnabled":
			common.WeChatAuthEnabled = boolValue
		case "TelegramOAuthEnabled":
			common.TelegramOAuthEnabled = boolValue
		case "TurnstileCheckEnabled":
			common.TurnstileCheckEnabled = boolValue
		case "RegisterEnabled":
			common.RegisterEnabled = boolValue
		case "RegisterCaptchaEnabled":
			common.RegisterCaptchaEnabled = boolValue
		case "EmailQQNumericOnlyEnabled":
			common.EmailQQNumericOnlyEnabled = boolValue
		case "RegisterIPRateLimitEnabled":
			common.RegisterIPRateLimitEnabled = boolValue
		case "PasswordResetCaptchaEnabled":
			common.PasswordResetCaptchaEnabled = boolValue
		case "PasswordResetEmailLimitEnabled":
			common.PasswordResetEmailLimitEnabled = boolValue
		case "LoginCaptchaEnabled":
			common.LoginCaptchaEnabled = boolValue
		case "LoginLockoutEnabled":
			common.LoginLockoutEnabled = boolValue
		case "LoginEmailCodeEnabled":
			common.LoginEmailCodeEnabled = boolValue
		case "EmailDomainRestrictionEnabled":
			common.EmailDomainRestrictionEnabled = boolValue
		case "EmailAliasRestrictionEnabled":
			common.EmailAliasRestrictionEnabled = boolValue
		case "AutomaticDisableChannelEnabled":
			common.AutomaticDisableChannelEnabled = boolValue
		case "AutomaticEnableChannelEnabled":
			common.AutomaticEnableChannelEnabled = boolValue
		case "QuotaRemindEnabled":
			common.QuotaRemindEnabled = boolValue
		case "LogConsumeEnabled":
			common.LogConsumeEnabled = boolValue
		case "LogResponseModelEnabled":
			common.LogResponseModelEnabled = boolValue
		case UserIpRecordEnabledOptionKey:
			common.UserIpRecordEnabled = boolValue
		case "DisplayInCurrencyEnabled":
			// 兼容旧字段：同步到新配置 general_setting.quota_display_type（运行时生效）
			// true -> USD, false -> TOKENS
			newVal := "USD"
			if !boolValue {
				newVal = "TOKENS"
			}
			if cfg := config.GlobalConfig.Get("general_setting"); cfg != nil {
				_ = config.UpdateConfigFromMap(cfg, map[string]string{"quota_display_type": newVal})
			}
		case "DisplayTokenStatEnabled":
			common.DisplayTokenStatEnabled = boolValue
		case "DrawingEnabled":
			common.DrawingEnabled = boolValue
		case "TaskEnabled":
			common.TaskEnabled = boolValue
		case "TaskPluginEnabled":
			constant.TaskPluginEnabled = boolValue
			jsplugin.DefaultRegistry.SetEnabled(boolValue)
		case "DataExportEnabled":
			common.DataExportEnabled = boolValue
		case "DefaultCollapseSidebar":
			common.DefaultCollapseSidebar = boolValue
		case "MjNotifyEnabled":
			setting.MjNotifyEnabled = boolValue
		case "MjAccountFilterEnabled":
			setting.MjAccountFilterEnabled = boolValue
		case "MjModeClearEnabled":
			setting.MjModeClearEnabled = boolValue
		case "MjForwardUrlEnabled":
			setting.MjForwardUrlEnabled = boolValue
		case "MjActionCheckSuccessEnabled":
			setting.MjActionCheckSuccessEnabled = boolValue
		case "DemoSiteEnabled":
			operation_setting.DemoSiteEnabled = boolValue
		case "SelfUseModeEnabled":
			if operation_setting.SelfUseModeEnabled != boolValue {
				operation_setting.SelfUseModeEnabled = boolValue
				InvalidatePricingCache()
			}
		case "ModelRequestRateLimitEnabled":
			setting.ModelRequestRateLimitEnabled = boolValue
		case "SMTPSSLEnabled":
			common.SMTPSSLEnabled = boolValue
		case "SMTPStartTLSEnabled":
			common.SMTPStartTLSEnabled = boolValue
		case "SMTPInsecureSkipVerify":
			common.SMTPInsecureSkipVerify = boolValue
		case "SMTPForceAuthLogin":
			common.SMTPForceAuthLogin = boolValue
		case "WorkerAllowHttpImageRequestEnabled":
			system_setting.WorkerAllowHttpImageRequestEnabled = boolValue
		case "DefaultUseAutoGroup":
			setting.DefaultUseAutoGroup = boolValue
		case "ExposeRatioEnabled":
			ratio_setting.SetExposeRatioEnabled(boolValue)
		}
	}
	if key == setting.TaskPluginDisabledFactoryKeysKey {
		jsplugin.DefaultRegistry.SetDisabledFactoryKeys(setting.ParseTaskPluginDisabledFactoryKeys(value))
	}
	switch key {
	case "EmailDomainWhitelist":
		common.EmailDomainWhitelist, _ = common.ParseEmailDomains(value)
	case "SMTPServer":
		common.SMTPServer = value
	case "SMTPPort":
		intValue, _ := strconv.Atoi(value)
		common.SMTPPort = intValue
	case "SMTPAccount":
		common.SMTPAccount = value
	case "SMTPFrom":
		common.SMTPFrom = value
	case "SMTPToken":
		common.SMTPToken = value
	case "ServerAddress":
		system_setting.ServerAddress = value
	case "TaskPublicAddress":
		system_setting.TaskPublicAddress = value
	case "WorkerUrl":
		system_setting.WorkerUrl = value
	case "WorkerValidKey":
		system_setting.WorkerValidKey = value
	case "PayAddress":
		operation_setting.PayAddress = value
	case "Chats":
		err = setting.UpdateChatsByJsonString(value)
	case "AutoGroups":
		err = setting.UpdateAutoGroupsByJsonString(value)
	case "MaxTokenAutoGroups":
		err = setting.UpdateMaxTokenAutoGroups(value)
	case "CustomCallbackAddress":
		operation_setting.CustomCallbackAddress = value
	case "EpayId":
		operation_setting.EpayId = value
	case "EpayKey":
		operation_setting.EpayKey = value
	case "Price":
		operation_setting.Price, _ = strconv.ParseFloat(value, 64)
	case "USDExchangeRate":
		operation_setting.USDExchangeRate, _ = strconv.ParseFloat(value, 64)
	case "MinTopUp":
		operation_setting.MinTopUp, _ = strconv.Atoi(value)
	case "StripeApiSecret":
		setting.StripeApiSecret = value
	case "StripeWebhookSecret":
		setting.StripeWebhookSecret = value
	case "StripePriceId":
		setting.StripePriceId = value
	case "StripeUnitPrice":
		setting.StripeUnitPrice, _ = strconv.ParseFloat(value, 64)
	case "StripeMinTopUp":
		setting.StripeMinTopUp, _ = strconv.Atoi(value)
	case "StripePromotionCodesEnabled":
		setting.StripePromotionCodesEnabled = value == "true"
	case "CreemApiKey":
		setting.CreemApiKey = value
	case "CreemProducts":
		setting.CreemProducts = value
	case "CreemTestMode":
		setting.CreemTestMode = value == "true"
	case "CreemWebhookSecret":
		setting.CreemWebhookSecret = value
	case "WaffoEnabled":
		setting.WaffoEnabled = value == "true"
	case "WaffoApiKey":
		setting.WaffoApiKey = value
	case "WaffoPrivateKey":
		setting.WaffoPrivateKey = value
	case "WaffoPublicCert":
		setting.WaffoPublicCert = value
	case "WaffoSandboxPublicCert":
		setting.WaffoSandboxPublicCert = value
	case "WaffoSandboxApiKey":
		setting.WaffoSandboxApiKey = value
	case "WaffoSandboxPrivateKey":
		setting.WaffoSandboxPrivateKey = value
	case "WaffoSandbox":
		setting.WaffoSandbox = value == "true"
	case "WaffoMerchantId":
		setting.WaffoMerchantId = value
	case "WaffoNotifyUrl":
		setting.WaffoNotifyUrl = value
	case "WaffoReturnUrl":
		setting.WaffoReturnUrl = value
	case "WaffoSubscriptionReturnUrl":
		setting.WaffoSubscriptionReturnUrl = value
	case "WaffoCurrency":
		setting.WaffoCurrency = value
	case "WaffoUnitPrice":
		setting.WaffoUnitPrice, _ = strconv.ParseFloat(value, 64)
	case "WaffoMinTopUp":
		setting.WaffoMinTopUp, _ = strconv.Atoi(value)
	case "WaffoPancakeMerchantID":
		setting.WaffoPancakeMerchantID = value
	case "WaffoPancakePrivateKey":
		setting.WaffoPancakePrivateKey = value
	case "WaffoPancakeReturnURL":
		setting.WaffoPancakeReturnURL = value
	case "WaffoPancakeStoreID":
		setting.WaffoPancakeStoreID = value
	case "WaffoPancakeProductID":
		setting.WaffoPancakeProductID = value
	case "WaffoPancakeUnitPrice":
		setting.WaffoPancakeUnitPrice, _ = strconv.ParseFloat(value, 64)
	case "WaffoPancakeMinTopUp":
		setting.WaffoPancakeMinTopUp, _ = strconv.Atoi(value)
	case "WaffoPancakeFeePassThrough":
		setting.WaffoPancakeFeePassThrough = value == "true"
	case "WaffoPancakeFeeRate":
		setting.WaffoPancakeFeeRate, _ = strconv.ParseFloat(value, 64)
	case "WaffoPancakeFeeFixed":
		setting.WaffoPancakeFeeFixed, _ = strconv.ParseFloat(value, 64)
	case "TopupGroupRatio":
		err = common.UpdateTopupGroupRatioByJSONString(value)
	case "GitHubClientId":
		common.GitHubClientId = value
	case "GitHubClientSecret":
		common.GitHubClientSecret = value
	case "LinuxDOClientId":
		common.LinuxDOClientId = value
	case "LinuxDOClientSecret":
		common.LinuxDOClientSecret = value
	case "LinuxDOMinimumTrustLevel":
		common.LinuxDOMinimumTrustLevel, _ = strconv.Atoi(value)
	case "Footer":
		common.Footer = value
	case "SystemName":
		common.SystemName = value
	case "Logo":
		common.Logo = value
	case "WeChatServerAddress":
		common.WeChatServerAddress = value
	case "WeChatServerToken":
		common.WeChatServerToken = value
	case "WeChatAccountQRCodeImageURL":
		common.WeChatAccountQRCodeImageURL = value
	case "TelegramBotToken":
		common.TelegramBotToken = value
	case "TelegramBotName":
		common.TelegramBotName = value
	case "TurnstileSiteKey":
		common.TurnstileSiteKey = value
	case "TurnstileSecretKey":
		common.TurnstileSecretKey = value
	case "RegisterIPRateLimitNum":
		common.RegisterIPRateLimitNum, _ = strconv.Atoi(value)
	case "RegisterIPRateLimitMinutes":
		common.RegisterIPRateLimitMinutes, _ = strconv.Atoi(value)
	case "PasswordResetEmailCooldownSeconds":
		common.PasswordResetEmailCooldownSeconds, _ = strconv.Atoi(value)
	case "PasswordResetEmailDailyMax":
		common.PasswordResetEmailDailyMax, _ = strconv.Atoi(value)
	case "PasswordResetLinkValidMinutes":
		common.PasswordResetLinkValidMinutes, _ = strconv.Atoi(value)
	case "LoginLockoutMaxFailures":
		common.LoginLockoutMaxFailures, _ = strconv.Atoi(value)
	case "LoginLockoutMinutes":
		common.LoginLockoutMinutes, _ = strconv.Atoi(value)
	case "LoginEmailCodeTrustMinutes":
		common.LoginEmailCodeTrustMinutes, _ = strconv.Atoi(value)
	case PrivilegedSignInReviewOptionKey:
		common.PrivilegedSignInReviewRequired = value == "true"
	case UserIpRecordDaysOptionKey:
		// A value that somebody wrote into the database by hand must not
		// delete everything.
		if days, err := strconv.Atoi(value); err == nil && days >= 1 && days <= common.MaxUserIpRecordDays {
			common.UserIpRecordDays = days
		}
	case "QuotaForNewUser":
		common.QuotaForNewUser, _ = strconv.Atoi(value)
	case "QuotaForInviter":
		common.QuotaForInviter, _ = strconv.Atoi(value)
	case "QuotaForInvitee":
		common.QuotaForInvitee, _ = strconv.Atoi(value)
	case "InviteRechargeThresholdQuota":
		common.InviteRechargeThresholdQuota, _ = strconv.Atoi(value)
	case "InviteRewardExpireDays":
		common.InviteRewardExpireDays, _ = strconv.Atoi(value)
	case "InviteRewardExpireOnlyWhenUnused":
		common.InviteRewardExpireOnlyWhenUnused = value == "true"
	case operation_setting.InviteCommissionPercentKey, operation_setting.InviteCommissionCapQuotaKey, operation_setting.InviteCommissionCapScopeKey, operation_setting.InviteCommissionSinceKey:
		operation_setting.ApplyInviteCommissionOption(key, value)
	case operation_setting.InviteAbuseBanEnabledKey, operation_setting.InviteAbuseBanThresholdKey,
		operation_setting.InviteAbuseBanMinRedeemQuotaKey, operation_setting.InviteAbuseBanExemptPaidInviterKey:
		applyInviteAbuseOption(key, value)
	case "QuotaRemindThreshold":
		common.QuotaRemindThreshold, _ = strconv.Atoi(value)
	case "PreConsumedQuota":
		common.PreConsumedQuota, _ = strconv.Atoi(value)
	case "ModelRequestRateLimitCount":
		setting.ModelRequestRateLimitCount, _ = strconv.Atoi(value)
	case "ModelRequestRateLimitDurationMinutes":
		setting.ModelRequestRateLimitDurationMinutes, _ = strconv.Atoi(value)
	case "ModelRequestRateLimitSuccessCount":
		setting.ModelRequestRateLimitSuccessCount, _ = strconv.Atoi(value)
	case "ModelRequestRateLimitGroup":
		err = setting.UpdateModelRequestRateLimitGroupByJSONString(value)
	case "ModelRequestRateLimitModel":
		err = setting.UpdateModelRequestRateLimitModelByJSONString(value)
	case "RetryTimes":
		common.RetryTimes, _ = strconv.Atoi(value)
	case "DataExportInterval":
		common.DataExportInterval, _ = strconv.Atoi(value)
	case "DataExportDefaultTime":
		common.DataExportDefaultTime = value
	case "GroupRatio":
		err = ratio_setting.UpdateGroupRatioByJSONString(value)
	case "GroupGroupRatio":
		err = ratio_setting.UpdateGroupGroupRatioByJSONString(value)
	case "UserUsableGroups":
		err = setting.UpdateUserUsableGroupsByJSONString(value)
	case "TopUpLink":
		common.TopUpLink = value
	//case "ChatLink":
	//	common.ChatLink = value
	//case "ChatLink2":
	//	common.ChatLink2 = value
	case "ChannelDisableThreshold":
		common.ChannelDisableThreshold, _ = strconv.ParseFloat(value, 64)
	case "QuotaPerUnit":
		common.QuotaPerUnit, _ = strconv.ParseFloat(value, 64)
	case "AutomaticDisableKeywords":
		operation_setting.AutomaticDisableKeywordsFromString(value)
	case "AutomaticDisableStatusCodes":
		err = operation_setting.AutomaticDisableStatusCodesFromString(value)
	case "AutomaticRetryStatusCodes":
		err = operation_setting.AutomaticRetryStatusCodesFromString(value)
	case "PayMethods":
		err = operation_setting.UpdatePayMethodsByJsonString(value)
	case "WaffoPayMethods":
		// WaffoPayMethods is read directly from OptionMap via setting.GetWaffoPayMethods().
		// The value is already stored in OptionMap at the top of this function (line: common.OptionMap[key] = value).
		// No additional in-memory variable to update.
	}
	return err
}

// handleConfigUpdate 处理分层配置更新，返回是否已处理
func handleConfigUpdate(key, value string) bool {
	if key == operation_setting.ToolPriceOptionKey {
		operation_setting.LoadToolPricesFromJSONString(value)
		return true
	}
	if key == operation_setting.TopUpPromotionsOptionKey {
		operation_setting.LoadTopUpPromotions(value)
		return true
	}
	if key == billing_setting.NovelAIPricingOptionKey {
		billing_setting.LoadNovelAIPricing(value)
		return true
	}
	if operation_setting.IsGroupAccessOptionKey(key) {
		operation_setting.LoadGroupAccessOption(key, value)
		return true
	}
	if operation_setting.IsGroupBillingOptionKey(key) {
		operation_setting.LoadGroupBillingOption(key, value)
		return true
	}
	if operation_setting.IsEmptyRefundOptionKey(key) {
		operation_setting.LoadEmptyRefundOption(key, value)
		return true
	}
	if operation_setting.IsModelSquareOptionKey(key) {
		operation_setting.LoadModelSquareOption(key, value)
		return true
	}

	parts := strings.SplitN(key, ".", 2)
	if len(parts) != 2 {
		return false // 不是分层配置
	}

	configName := parts[0]
	configKey := parts[1]

	// 获取配置对象
	cfg := config.GlobalConfig.Get(configName)
	if cfg == nil {
		return false // 未注册的配置
	}

	// 更新配置
	configMap := map[string]string{
		configKey: value,
	}
	config.UpdateConfigFromMap(cfg, configMap)

	// 特定配置的后处理
	if configName == "performance_setting" {
		performance_setting.UpdateAndSync()
	}

	return true // 已处理
}
