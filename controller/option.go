package controller

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/console_setting"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/perf_metrics_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
)

var completionRatioMetaOptionKeys = []string{
	"ModelPrice",
	"ModelRatio",
	"CompletionRatio",
	"CacheRatio",
	"CreateCacheRatio",
	"ImageRatio",
	"AudioRatio",
	"AudioCompletionRatio",
}

func isPaymentComplianceOptionKey(key string) bool {
	return strings.HasPrefix(key, "payment_setting.compliance_")
}

// optionArea is the part of the console an option key belongs to. It decides
// who may read and write the key through the settings API, on top of the
// option permission of the route (field-level authorization, ASVS 8.2.3).
type optionArea int

const (
	// optionAreaGeneral needs only the route's option permission.
	optionAreaGeneral optionArea = iota
	// optionAreaPaymentGateway: the Payment Gateway section, payment_gateway.
	optionAreaPaymentGateway
	// optionAreaPaymentStatus: whether the compliance terms are confirmed,
	// read like a general setting (every signed-in user gets it from
	// /api/user/topup/info); only the compliance route sets it.
	optionAreaPaymentStatus
	// optionAreaBilling: quota, currency, pricing, group pricing and check-in
	// rewards. Writes also need billing:write, so a deputy admin cannot mint
	// quota or reprice through settings.
	optionAreaBilling
	// optionAreaModelAudit: the model audit settings, model_audit.
	optionAreaModelAudit
	// optionAreaPlugin: task plugin and request processing settings, plugin.
	optionAreaPlugin
	// optionAreaRootOnly: the privileged sign-in review hold, which only
	// root clears (any option reader may see it).
	optionAreaRootOnly
	// optionAreaUserIp: the recording of the users' addresses. Nobody but root
	// sees them, so nobody else gets to see or change the settings.
	optionAreaUserIp
)

// billingOptionKeys and billingOptionKeyPrefixes are the keys the Billing &
// Payment sections other than Payment Gateway edit, besides the model pricing
// keys (model.IsModelPricingOption).
var (
	billingOptionKeys = []string{
		"QuotaForNewUser", "QuotaForInviter", "QuotaForInvitee", "InviteRechargeThresholdQuota",
		"InviteRewardExpireDays", "InviteRewardExpireOnlyWhenUnused", "TopUpLink", "PreConsumedQuota",
		"QuotaPerUnit", "USDExchangeRate", "DisplayInCurrencyEnabled", "DisplayTokenStatEnabled",
		"general_setting.quota_display_type", "general_setting.custom_currency_symbol", "general_setting.custom_currency_exchange_rate",
		"ExposeRatioEnabled", "TopupGroupRatio", "GroupRatio", "UserUsableGroups", "GroupGroupRatio",
		"AutoGroups", "MaxTokenAutoGroups", "DefaultUseAutoGroup", billing_setting.NovelAIPricingOptionKey,
	}
	billingOptionKeyPrefixes = []string{
		"quota_setting.", "checkin_setting.", "group_access_setting.", "group_billing_setting.",
		"group_ratio_setting.", "billing_setting.", "tool_price_setting.", operation_setting.EmptyRefundOptionPrefix,
	}
	pluginOptionKeys = []string{"TaskPluginEnabled", setting.TaskPluginMarketplaceSourcesKey, setting.TaskPluginDisabledFactoryKeysKey}
	// privilegedSignInTrustOptionKeys are what OIDC and WeChat sign-ins and
	// the password reset link trust: the identity endpoints and their
	// secrets, mail delivery and ServerAddress. A change by an actor below
	// root turns the privileged sign-in review hold on (holdPrivilegedSignIns).
	privilegedSignInTrustOptionKeys = append([]string{
		"oidc.client_id", "oidc.client_secret", "oidc.well_known", "oidc.authorization_endpoint", "oidc.token_endpoint", "oidc.user_info_endpoint",
		"WeChatServerAddress", "WeChatServerToken",
		"ServerAddress",
	}, common.MailOptionKeys...)
)

// optionKeyArea returns the area of an option key.
func optionKeyArea(key string) optionArea {
	switch {
	case key == model.PrivilegedSignInReviewOptionKey:
		return optionAreaRootOnly
	case key == model.UserIpRecordEnabledOptionKey || key == model.UserIpRecordDaysOptionKey:
		return optionAreaUserIp
	case key == "payment_setting.compliance_confirmed" || key == "payment_setting.compliance_terms_version":
		return optionAreaPaymentStatus
	case model.IsPaymentGatewayOptionKey(key):
		return optionAreaPaymentGateway
	case operation_setting.IsFingerprintOptionKey(key):
		return optionAreaModelAudit
	case slices.Contains(pluginOptionKeys, key) || strings.HasPrefix(key, "request_plugin_setting."):
		return optionAreaPlugin
	case model.IsModelPricingOption(key) || slices.Contains(billingOptionKeys, key) || slices.Contains(operation_setting.InviteCommissionOptionKeys, key) ||
		slices.ContainsFunc(billingOptionKeyPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) }):
		return optionAreaBilling
	}
	return optionAreaGeneral
}

// isExactOptionKey reports whether key can name only its own setting. The area
// checks compare keys exactly, but MySQL matches the options key column case-
// and accent-insensitively, skips ignorable characters and, in older
// collations, trailing spaces: 'payaddress' would reach the PayAddress row as
// a general setting. Setting names are plain ASCII, so a key with any other
// character, or another letter case of a key the server knows, is refused.
func isExactOptionKey(key string) bool {
	plain := key != "" && !strings.ContainsFunc(key, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != '-'
	})
	if !plain {
		return false
	}
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	if _, known := common.OptionMap[key]; known {
		return true
	}
	for known := range common.OptionMap {
		if strings.EqualFold(known, key) {
			return false
		}
	}
	return true
}

// optionAccess is what the caller may do with each option area. It is built
// once per request from one capability matrix (a single deputy lookup),
// before OptionMapRWMutex is taken. A scoped personal access token keeps
// only the permissions its scopes also grant, so an area with its own
// permission (payment gateway, model audit, plugins, billing writes) needs
// that scope besides option:read/write, as the area's own routes do.
type optionAccess struct {
	root    bool
	allowed authz.PermissionsMap
}

func newOptionAccess(c *gin.Context) optionAccess {
	role := c.GetInt("role")
	allowed := authz.Capabilities(c.GetInt("id"), role)
	for resource, actions := range allowed {
		for action, granted := range actions {
			actions[action] = granted && middleware.AccessTokenGrants(c, authz.Permission{Resource: resource, Action: action})
		}
	}
	return optionAccess{root: role >= common.RoleRootUser, allowed: allowed}
}

func (access optionAccess) can(permission authz.Permission) bool {
	return access.allowed[permission.Resource][permission.Action]
}

// canRead reports whether GET /api/option/ may show the key. The route also
// serves the Plugins and Model audit pages, so their keys need only plugin or
// model_audit; every other key needs option:read.
func (access optionAccess) canRead(key string) bool {
	switch optionKeyArea(key) {
	case optionAreaPaymentGateway:
		return access.can(authz.OptionRead) && access.can(authz.PaymentGatewayRead)
	case optionAreaModelAudit:
		return access.can(authz.ModelAuditRead)
	case optionAreaPlugin:
		return access.can(authz.PluginRead)
	case optionAreaUserIp:
		return access.root && access.can(authz.OptionRead)
	}
	return access.can(authz.OptionRead)
}

// canWrite reports whether PUT /api/option/ may change the key: plugin and
// model audit keys need plugin or model_audit write, every other key
// option:write and the area's own permission.
func (access optionAccess) canWrite(key string) bool {
	switch optionKeyArea(key) {
	case optionAreaModelAudit:
		return access.can(authz.ModelAuditWrite)
	case optionAreaPlugin:
		return access.can(authz.PluginWrite)
	}
	if !access.can(authz.OptionWrite) {
		return false
	}
	switch optionKeyArea(key) {
	case optionAreaPaymentGateway, optionAreaPaymentStatus:
		return access.can(authz.PaymentGatewayWrite)
	case optionAreaBilling:
		return access.can(authz.BillingWrite)
	case optionAreaRootOnly, optionAreaUserIp:
		return access.root
	}
	return true
}

func isPositiveOptionValue(value string) bool {
	intValue, err := strconv.Atoi(strings.TrimSpace(value))
	if err == nil {
		return intValue > 0
	}
	floatValue, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	return err == nil && floatValue > 0
}

func collectModelNamesFromOptionValue(raw string, modelNames map[string]struct{}) {
	if strings.TrimSpace(raw) == "" {
		return
	}

	var parsed map[string]any
	if err := common.UnmarshalJsonStr(raw, &parsed); err != nil {
		return
	}

	for modelName := range parsed {
		modelNames[modelName] = struct{}{}
	}
}

func buildCompletionRatioMetaValue(optionValues map[string]string) string {
	modelNames := make(map[string]struct{})
	for _, key := range completionRatioMetaOptionKeys {
		collectModelNamesFromOptionValue(optionValues[key], modelNames)
	}

	meta := make(map[string]ratio_setting.CompletionRatioInfo, len(modelNames))
	for modelName := range modelNames {
		meta[modelName] = ratio_setting.GetCompletionRatioInfo(modelName)
	}

	jsonBytes, err := common.Marshal(meta)
	if err != nil {
		return "{}"
	}
	return string(jsonBytes)
}

// GetOptions lists the settings the caller may read: secret keys never, and
// the keys of an area the caller may not read (optionAccess.canRead) neither.
// The computed entries appended below are general or billing settings, listed
// only with option:read.
func GetOptions(c *gin.Context) {
	var options []*model.Option
	optionValues := make(map[string]string)
	access := newOptionAccess(c)
	common.OptionMapRWMutex.Lock()
	for k, v := range common.OptionMap {
		if k == "theme.frontend" || k == "billing_setting.billing_mode" || k == "billing_setting.billing_expr" || k == "ResendKeyConfigured" ||
			k == model.KeepLoginAcrossRestartSourceOptionKey || k == billing_setting.NovelAIPricingOptionKey {
			continue
		}
		if !access.canRead(k) {
			continue
		}
		value := common.Interface2String(v)
		isSensitiveKey := strings.HasSuffix(k, "Token") ||
			strings.HasSuffix(k, "Secret") ||
			strings.HasSuffix(k, "Key") ||
			strings.HasSuffix(k, "secret") ||
			strings.HasSuffix(k, "api_key") ||
			strings.HasSuffix(k, "private_key")
		if isSensitiveKey {
			continue
		}
		options = append(options, &model.Option{
			Key:   k,
			Value: value,
		})
		if slices.Contains(completionRatioMetaOptionKeys, k) {
			optionValues[k] = value
		}
	}
	readsSettings := access.can(authz.OptionRead)
	if readsSettings {
		options = append(options, &model.Option{
			Key: "ResendKeyConfigured", Value: strconv.FormatBool(strings.TrimSpace(common.OptionMap["ResendApiKey"]) != ""),
		})
		// Where this node's running login signing key came from (env,
		// database or random); the key itself is never in OptionMap or in
		// this response.
		options = append(options, &model.Option{
			Key: model.KeepLoginAcrossRestartSourceOptionKey, Value: string(common.SessionSecretSource),
		})
	}
	common.OptionMapRWMutex.Unlock()
	if !readsSettings {
		c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": options})
		return
	}
	// Display the same effective expressions used by pricing and settlement,
	// including built-in defaults absent from persisted administrator options.
	for key, values := range map[string]map[string]string{
		"billing_setting.billing_mode": billing_setting.GetBillingModeCopy(),
		"billing_setting.billing_expr": billing_setting.GetBillingExprCopy(),
	} {
		encoded, err := common.Marshal(values)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": err.Error()})
			return
		}
		options = append(options, &model.Option{Key: key, Value: string(encoded)})
	}
	// The NovelAI price table in effect: its defaults until it is first saved.
	options = append(options, &model.Option{Key: billing_setting.NovelAIPricingOptionKey, Value: billing_setting.NovelAIPricingJSON()})
	options = append(options, &model.Option{
		Key:   "CompletionRatioMeta",
		Value: buildCompletionRatioMetaValue(optionValues),
	})
	c.JSON(http.StatusOK, gin.H{
		"success":         true,
		"message":         "",
		"data":            options,
		"channel_monitor": operation_setting.ResolveMonitorSetting(),
	})
}

// GetClientIP shows the root administrator the client IP the server derives
// for their own request, and how TRUSTED_PROXIES is set. An administrator
// compares the IP with their real public address before turning on the
// per-network registration limit: behind a proxy the server does not trust,
// every visitor has the proxy's address.
//
// Fields of data:
//   - ip: the client IP of this request.
//   - trusted_proxies_configured: TRUSTED_PROXIES is set (to a list or to
//     none) rather than left to the built-in private-network defaults.
//   - trusted_proxies_catch_all: the list trusts every IPv4 or every IPv6
//     address, through one range or several (0.0.0.0/0, ::/0, 0.0.0.0/1
//     with 128.0.0.0/1 or the like). Then any client can choose the IP the
//     server sees for it with X-Forwarded-For, and so get around the
//     per-network limits, even though ip looks right; the list must name only
//     the proxies' own addresses.
func GetClientIP(c *gin.Context) {
	trustedProxies, usedDefaults, _ := common.ResolveTrustedProxies(os.Getenv("TRUSTED_PROXIES"))
	common.ApiSuccess(c, gin.H{
		"ip":                         c.ClientIP(),
		"trusted_proxies_configured": !usedDefaults,
		"trusted_proxies_catch_all":  common.TrustedProxiesCatchAll(trustedProxies),
	})
}

type OptionUpdateRequest struct {
	Key     string         `json:"key"`
	Value   any            `json:"value"`
	Options []OptionUpdate `json:"options,omitempty"`
	// MailTest is needed for some of the settings that sign-ins with an email
	// code depend on (checkLoginEmailSettings).
	MailTest *MailTestConfirmation `json:"mail_test,omitempty"`
}

type OptionUpdate struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
}

func UpdatePasskeyDomains(c *gin.Context) {
	var request struct {
		RPID                *string `json:"rp_id"`
		LegacyRPIDs         *string `json:"legacy_rp_ids"`
		Origins             *string `json:"origins"`
		Preview             bool    `json:"preview"`
		RemovalConfirmation string  `json:"removal_confirmation"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || request.RPID == nil || request.LegacyRPIDs == nil || request.Origins == nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	change, err := model.UpdatePasskeyDomainOptions(map[string]string{
		"passkey.rp_id": *request.RPID, "passkey.legacy_rp_ids": *request.LegacyRPIDs, "passkey.origins": *request.Origins,
	}, request.Preview, request.RemovalConfirmation)
	if err != nil {
		writePasskeyDomainSettingsError(c, err)
		if !request.Preview {
			recordPasskeyDomainAudit(c, change, request.RemovalConfirmation != "", err)
		}
		return
	}
	if !request.Preview {
		recordPasskeyDomainAudit(c, change, request.RemovalConfirmation != "", nil)
	}
	common.ApiSuccess(c, change)
}

func writePasskeyDomainSettingsError(c *gin.Context, err error) {
	var removal *model.PasskeyDomainRemovalError
	if errors.As(err, &removal) {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Review the affected Passkeys and confirm the domain removal. If the settings or impact have changed, confirmation is required again."), gin.H{
			"code": "PASSKEY_RP_ID_REMOVAL_CONFIRMATION_REQUIRED",
			"data": removal.Change,
		})
		return
	}
	if errors.Is(err, system_setting.ErrPasskeyRPIDInvalid) {
		writeSecurityOperationError(c, err)
		return
	}
	common.ApiError(c, err)
}

// decodeOptionGroup reads the options one save of a settings form changed,
// {"options":{key:value}}. Options outside the form's group are refused: PUT
// /api/option/ checks some of them before saving. When ok is false the
// request has been answered.
func decodeOptionGroup(c *gin.Context, inGroup func(key string) bool) (values map[string]string, ok bool) {
	var request struct {
		Options map[string]any `json:"options"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || len(request.Options) == 0 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return nil, false
	}
	values = make(map[string]string, len(request.Options))
	for key, value := range request.Options {
		if !inGroup(key) {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return nil, false
		}
		values[key] = common.Interface2String(value)
	}
	return values, true
}

// saveOptionGroup saves the options together, all of them or none, and
// answers the request.
func saveOptionGroup(c *gin.Context, values map[string]string) {
	if err := model.UpdateOptionsBulk(values); err != nil {
		common.ApiError(c, err)
		return
	}
	// Like PUT /api/option/: the name of each saved option, not its value.
	for _, key := range slices.Sorted(maps.Keys(values)) {
		recordManageAudit(c, "option.update", map[string]any{"key": key})
	}
	common.ApiSuccess(c, nil)
}

// UpdateInviteCommissionOptions saves the invite commission's options that one
// save of the settings form changed, all of them or none: a new rate must not
// pay without the cap that was entered with it.
func UpdateInviteCommissionOptions(c *gin.Context) {
	if !newOptionAccess(c).canWrite(operation_setting.InviteCommissionPercentKey) {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	values, ok := decodeOptionGroup(c, func(key string) bool {
		return slices.Contains(operation_setting.InviteCommissionOptionKeys, key)
	})
	if !ok {
		return
	}
	if isPositiveOptionValue(values[operation_setting.InviteCommissionPercentKey]) && !operation_setting.IsPaymentComplianceConfirmed() {
		common.ApiErrorT(c, "Payment, redemption, subscription, and invitation reward features are disabled. The administrator must confirm compliance terms before enabling them.")
		return
	}
	saveOptionGroup(c, values)
}

// UpdateEmptyRefundOptions saves the empty response refund's options that one
// save of the settings form changed, all of them or none: turning it on must
// not come before the limits entered with it.
func UpdateEmptyRefundOptions(c *gin.Context) {
	if !newOptionAccess(c).canWrite(operation_setting.EmptyRefundOptionPrefix + "enabled") {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	values, ok := decodeOptionGroup(c, operation_setting.IsEmptyRefundOptionKey)
	if !ok {
		return
	}
	startTime := strconv.FormatInt(operation_setting.GetEmptyRefundSetting().StartTime, 10)
	if values[operation_setting.EmptyRefundOptionPrefix+"enabled"] == "true" && cmp.Or(values[operation_setting.EmptyRefundOptionPrefix+"start_time"], startTime) == "0" {
		common.ApiErrorT(c, "Set the start time before you turn on refunds")
		return
	}
	saveOptionGroup(c, values)
}

// UpdateOption saves one setting, {"key":…,"value":…}, or the settings that one
// save of a form changed, {"options":[{"key":…,"value":…},…]}: all of them or
// none, and each is checked against the others of the request.
func UpdateOption(c *gin.Context) {
	var request OptionUpdateRequest
	err := common.DecodeJson(c.Request.Body, &request)
	if err != nil || len(request.Options) > 0 && request.Key != "" {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	updates := request.Options
	if len(updates) == 0 {
		updates = []OptionUpdate{{Key: request.Key, Value: request.Value}}
	}
	values := make(map[string]string, len(updates))
	access := newOptionAccess(c)
	for _, update := range updates {
		if !isExactOptionKey(update.Key) {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Setting keys must match the setting name exactly"))
			return
		}
		// The area check comes before any validation with side effects; a
		// refused key stores nothing.
		if !access.canWrite(update.Key) {
			message := common.NewMessage("Unauthorized, insufficient privileges")
			if area := optionKeyArea(update.Key); area == optionAreaRootOnly || area == optionAreaUserIp {
				message = common.NewMessage("Only root can change this setting")
			}
			common.ApiErrorStatus(c, http.StatusForbidden, message)
			return
		}
		// Model prices have a transaction of their own.
		_, twice := values[update.Key]
		if twice || len(updates) > 1 && model.IsModelPricingOption(update.Key) {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
		switch value := update.Value.(type) {
		case bool, float64:
			values[update.Key] = common.Interface2String(value)
		default:
			values[update.Key] = fmt.Sprintf("%v", value)
		}
	}
	if slices.ContainsFunc(updates, func(update OptionUpdate) bool {
		return update.Key == announcementsOptionKey || update.Key == announcementMaxLengthOptionKey
	}) {
		// Held until the save, which must follow the check of the length.
		announcementLimitMu.Lock()
		defer announcementLimitMu.Unlock()
	}
	loginEmail := slices.ContainsFunc(updates, func(update OptionUpdate) bool { return slices.Contains(loginEmailSettingKeys, update.Key) })
	release := func() {}
	if loginEmail {
		// Held until the save, which must follow the check of all of them.
		loginEmailSettingsMutex.Lock()
		release = sync.OnceFunc(loginEmailSettingsMutex.Unlock)
		defer release()
	}
	for _, update := range updates {
		value, ok := checkOptionUpdate(c, update.Key, values)
		if !ok {
			return
		}
		values[update.Key] = value
	}
	if loginEmail && !checkLoginEmailSettings(c, values, request.MailTest, release) {
		return
	}
	saveOptionUpdates(c, updates, values)
}

// checkOptionUpdate checks the new value of key and returns it as it is to be
// stored. values holds the new values of all settings of the request. When ok
// is false the request has been answered.
func checkOptionUpdate(c *gin.Context, key string, values map[string]string) (stored string, ok bool) {
	value := values[key]
	// current is another setting as it will be after the request.
	current := func(key, saved string) string {
		if value, ok := values[key]; ok {
			return value
		}
		return saved
	}
	var err error
	switch key {
	case "QuotaForInviter", "QuotaForInvitee", operation_setting.InviteCommissionPercentKey:
		if isPositiveOptionValue(value) && !operation_setting.IsPaymentComplianceConfirmed() {
			common.ApiErrorT(c, "Payment, redemption, subscription, and invitation reward features are disabled. The administrator must confirm compliance terms before enabling them.")
			return "", false
		}
	default:
		if isPaymentComplianceOptionKey(key) {
			common.ApiErrorT(c, "Compliance confirmation fields cannot be changed through the general settings API")
			return "", false
		}
		// The request plugin API validates each instance config.
		if key == request_plugin_setting.InstancesOption {
			common.ApiErrorT(c, "Request plugin instances cannot be changed through the general settings API")
			return "", false
		}
		// Only publishing the notice sets the popup revision and its time.
		if key == noticePopupRevisionOptionKey || key == noticePopupPublishedAtOptionKey {
			common.ApiErrorT(c, "The popup revision is set by publishing the notice")
			return "", false
		}
		// ... and what the popup shows.
		if key == noticePopupSourceOptionKey || key == noticePopupContentOptionKey || key == noticePopupAnnouncementIdOptionKey {
			common.ApiErrorT(c, "The popup source and content are set by publishing a popup")
			return "", false
		}
	}
	if key == "TaskPublicAddress" && value != "" {
		if err := service.ValidateTaskArtifactBaseURL(value); err != nil {
			common.ApiError(c, err)
			return "", false
		}
	}
	switch key {
	case "GitHubOAuthEnabled":
		if value == "true" && current("GitHubClientId", common.GitHubClientId) == "" {
			common.ApiErrorT(c, "Cannot enable {{provider}}. Enter the {{provider}} Client ID and Client Secret first.", map[string]any{"provider": "GitHub OAuth"})
			return "", false
		}
	case "discord.enabled":
		if value == "true" && current("discord.client_id", system_setting.GetDiscordSettings().ClientId) == "" {
			common.ApiErrorT(c, "Cannot enable {{provider}}. Enter the {{provider}} Client ID and Client Secret first.", map[string]any{"provider": "Discord OAuth"})
			return "", false
		}
	case "oidc.enabled":
		if value == "true" && current("oidc.client_id", system_setting.GetOIDCSettings().ClientId) == "" {
			common.ApiErrorT(c, "Cannot enable {{provider}}. Enter the {{provider}} Client ID and Client Secret first.", map[string]any{"provider": "OIDC"})
			return "", false
		}
	case "LinuxDOOAuthEnabled":
		if value == "true" && current("LinuxDOClientId", common.LinuxDOClientId) == "" {
			common.ApiErrorT(c, "Cannot enable {{provider}}. Enter the {{provider}} Client ID and Client Secret first.", map[string]any{"provider": "LinuxDO OAuth"})
			return "", false
		}
	case "EmailDomainWhitelist":
		// Addresses are compared with the domains exactly, so they are stored in
		// one form, and what cannot be one is a mistake to correct.
		domains, unusable := common.ParseEmailDomains(value)
		if len(unusable) > 0 {
			common.ApiErrorT(c, "These entries are not email domains: {{entries}}. Enter one domain per line, for example example.com.", map[string]any{"entries": strings.Join(unusable, ", ")})
			return "", false
		}
		value = strings.Join(domains, ",")
	case "EmailDomainRestrictionEnabled":
		// Entries that are no domain have their own message, above.
		domains, unusable := common.ParseEmailDomains(current("EmailDomainWhitelist", strings.Join(common.EmailDomainWhitelist, ",")))
		if value == "true" && len(domains)+len(unusable) == 0 {
			common.ApiErrorT(c, "Cannot enable the email domain restriction. Enter the allowed email domains first.")
			return "", false
		}
	case "WeChatAuthEnabled":
		if value == "true" && current("WeChatServerAddress", common.WeChatServerAddress) == "" {
			common.ApiErrorT(c, "Cannot enable WeChat login. Enter the WeChat login settings first.")
			return "", false
		}
	case "TurnstileCheckEnabled":
		if value == "true" && current("TurnstileSiteKey", common.TurnstileSiteKey) == "" {
			common.ApiErrorT(c, "Cannot enable Turnstile verification. Enter the Turnstile settings first.")
			return "", false
		}
	case "TelegramOAuthEnabled":
		telegram := *system_setting.GetTelegramSettings()
		telegram.ClientID = current("telegram.client_id", telegram.ClientID)
		telegram.ClientSecret = current("telegram.client_secret", telegram.ClientSecret)
		if value == "true" && !telegram.IsConfigured() {
			c.JSON(http.StatusOK, gin.H{
				"success": false,
				"code":    "TELEGRAM_OAUTH_NOT_CONFIGURED",
				"message": "Telegram OAuth is not configured or enabled. Please contact your administrator.",
			})
			return "", false
		}
	case "theme.frontend":
		if value != "default" {
			common.ApiErrorT(c, "The Classic frontend has been removed. The theme can only be set to default")
			return "", false
		}
	case "GroupRatio":
		err = ratio_setting.CheckGroupRatio(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case "gemini.safety_settings":
		err = model_setting.ValidateGeminiSafetySettings(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case "claude.default_max_tokens":
		err = model_setting.ValidateClaudeDefaultMaxTokens(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case "perf_metrics_setting.status_window_hours":
		hours, parseErr := perf_metrics_setting.ParseStatusWindowHours(value)
		if parseErr != nil {
			common.ApiError(c, parseErr)
			return "", false
		}
		value = strconv.Itoa(hours)
	case operation_setting.ToolPriceOptionKey:
		err = operation_setting.ValidateToolPricesJSON(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case billing_setting.NovelAIPricingOptionKey:
		// Members left out keep their value in effect; every member is stored.
		value, err = billing_setting.NormalizeNovelAIPricingJSON(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case operation_setting.TopUpPromotionsOptionKey:
		// Assigns the ids of new activities and offers; the client refetches.
		value, err = operation_setting.NormalizeTopUpPromotionsInput(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case operation_setting.LogRejectTextsOptionKey:
		value, err = operation_setting.NormalizeLogRejectTexts(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case operation_setting.GroupAccessRulesOptionKey:
		// Resolve whitelist usernames to ids before storing; enforcement uses ids only.
		value, err = model.NormalizeGroupAccessRulesInput(value)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{
				"success": false,
				"message": err.Error(),
			})
			return "", false
		}
	case "ImageRatio":
		if err = common.UnmarshalJsonStr(value, new(map[string]float64)); err != nil {
			common.ApiErrorT(c, "Failed to set the image ratio: {{error}}", map[string]any{"error": err.Error()})
			return "", false
		}
	case "AudioRatio":
		if err = common.UnmarshalJsonStr(value, new(map[string]float64)); err != nil {
			common.ApiErrorT(c, "Failed to set the audio ratio: {{error}}", map[string]any{"error": err.Error()})
			return "", false
		}
	case "AudioCompletionRatio":
		if err = common.UnmarshalJsonStr(value, new(map[string]float64)); err != nil {
			common.ApiErrorT(c, "Failed to set the audio completion ratio: {{error}}", map[string]any{"error": err.Error()})
			return "", false
		}
	case "CreateCacheRatio":
		if err = common.UnmarshalJsonStr(value, new(map[string]float64)); err != nil {
			common.ApiErrorT(c, "Failed to set the cache creation ratio: {{error}}", map[string]any{"error": err.Error()})
			return "", false
		}
	case "ModelRequestRateLimitGroup":
		err = setting.CheckModelRequestRateLimitGroup(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case "ModelRequestRateLimitModel":
		err = setting.CheckModelRequestRateLimitModel(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case "AutomaticDisableStatusCodes":
		_, err = operation_setting.ParseHTTPStatusCodeRanges(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case "AutomaticRetryStatusCodes":
		_, err = operation_setting.ParseHTTPStatusCodeRanges(value)
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case "billing_setting.billing_expr":
		expressions := make(map[string]string)
		if err = common.UnmarshalJsonStr(value, &expressions); err != nil {
			common.ApiErrorT(c, "Billing expressions must be a JSON object mapping models to expressions: {{error}}", map[string]any{"error": err.Error()})
			return "", false
		}
		models := make([]string, 0, len(expressions))
		for modelName := range expressions {
			models = append(models, modelName)
		}
		sort.Strings(models)
		storedVariants := billing_setting.GetPluginBillingExprCopy()
		for _, modelName := range models {
			// A stored expression that no longer passes must not block the
			// others; the save checks the changed ones again.
			if saved, ok := billing_setting.GetBillingExpr(modelName); ok && saved == expressions[modelName] {
				continue
			}
			variants := make(map[string]any)
			for key, expression := range storedVariants {
				if plugin, name, ok := billing_setting.SplitPluginBillingExprKey(key); ok && name == modelName {
					variants[plugin] = expression
				}
			}
			err = model.ValidateModelPricing(modelName, model.PricingValues{
				"billing_setting.billing_expr":          expressions[modelName],
				billing_setting.PluginBillingExprOption: variants,
			})
			if err != nil {
				common.ApiErrorT(c, "Invalid billing expression for model {{model}}: {{error}}", map[string]any{"model": modelName, "error": err.Error()})
				return "", false
			}
		}
	case billing_setting.PluginBillingExprOption:
		var expressions map[string]string
		if err = common.UnmarshalJsonStr(value, &expressions); err != nil || expressions == nil {
			common.ApiErrorMsg(c, "plugin billing expressions must be a JSON object")
			return "", false
		}
		for key, expression := range expressions {
			plugin, name, valid := billing_setting.SplitPluginBillingExprKey(key)
			if !valid {
				common.ApiErrorMsg(c, "invalid plugin billing expression key: "+key)
				return "", false
			}
			if saved, ok := billing_setting.GetPluginBillingExpr(plugin, name); ok && saved == expression {
				continue
			}
			if err = model.ValidateModelPricing(name, model.PricingValues{
				billing_setting.PluginBillingExprOption: map[string]any{plugin: expression},
			}); err != nil {
				common.ApiError(c, err)
				return "", false
			}
		}
	case "console_setting.api_info":
		err = console_setting.ValidateConsoleSettings(value, "ApiInfo")
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case announcementsOptionKey:
		// Checked against the saved limit, not this node's copy: another
		// node may have lowered it a moment ago.
		savedLimit, readErr := model.GetStoredOptionValue(announcementMaxLengthOptionKey)
		if readErr != nil {
			common.ApiError(c, readErr)
			return "", false
		}
		savedLimit = current(announcementMaxLengthOptionKey, savedLimit)
		err = console_setting.ValidateAnnouncements(value, console_setting.EffectiveAnnouncementMaxLength(savedLimit))
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case announcementMaxLengthOptionKey:
		maxLength, parseErr := console_setting.ParseAnnouncementMaxLength(value)
		if parseErr != nil {
			common.ApiError(c, parseErr)
			return "", false
		}
		// Not below the longest saved announcement, read from the database
		// as another node may have saved the list a moment ago, so the list
		// stays saveable.
		announcements, readErr := model.GetStoredOptionValue(announcementsOptionKey)
		if readErr != nil {
			common.ApiError(c, readErr)
			return "", false
		}
		announcements = current(announcementsOptionKey, announcements)
		if longest := console_setting.LongestAnnouncementLength(announcements); maxLength < longest {
			common.ApiErrorT(c, "The longest saved announcement has {{length}} characters. The limit cannot be lower than that.", map[string]any{"length": longest})
			return "", false
		}
		value = strconv.Itoa(maxLength)
	case "console_setting.faq":
		err = console_setting.ValidateConsoleSettings(value, "FAQ")
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	case "console_setting.uptime_kuma_groups":
		err = console_setting.ValidateConsoleSettings(value, "UptimeKumaGroups")
		if err != nil {
			common.ApiError(c, err)
			return "", false
		}
	}
	return value, true
}

// saveOptionUpdates stores the checked settings of one request together and
// answers it.
func saveOptionUpdates(c *gin.Context, updates []OptionUpdate, values map[string]string) {
	// A change below root to what privileged sign-ins trust is saved
	// together with the review hold, in one transaction, so it never takes
	// effect without the hold.
	common.OptionMapRWMutex.RLock()
	trustChanged := slices.ContainsFunc(updates, func(update OptionUpdate) bool {
		return slices.Contains(privilegedSignInTrustOptionKeys, update.Key) && common.OptionMap[update.Key] != values[update.Key]
	})
	alreadyHeld := common.OptionMap[model.PrivilegedSignInReviewOptionKey] == "true"
	common.OptionMapRWMutex.RUnlock()
	holdSignIns := trustChanged && c.GetInt("role") < common.RoleRootUser
	if holdSignIns {
		values[model.PrivilegedSignInReviewOptionKey] = "true"
	}
	if slices.ContainsFunc(updates, func(update OptionUpdate) bool { return model.IsPasskeyDomainOption(update.Key) }) {
		change, err := model.UpdatePasskeyDomainOptions(values, false, "")
		if err != nil {
			writePasskeyDomainSettingsError(c, err)
			recordPasskeyDomainAudit(c, change, false, err)
			return
		}
		recordPasskeyDomainAudit(c, change, false, nil)
		for _, update := range updates {
			if !model.IsPasskeyDomainOption(update.Key) {
				recordManageAuditRow(c, 0, "option.update", map[string]any{"key": update.Key})
			}
		}
		if holdSignIns && !alreadyHeld {
			recordManageAuditRow(c, 0, "option.update", map[string]any{"key": model.PrivilegedSignInReviewOptionKey})
		}
		common.ApiSuccess(c, change)
		return
	}
	var err error
	if len(values) == 1 {
		err = model.UpdateOption(updates[0].Key, values[updates[0].Key])
	} else {
		err = model.UpdateOptionsBulk(values)
	}
	if err != nil {
		if errors.Is(err, system_setting.ErrPasskeyRPIDInvalid) {
			writeSecurityOperationError(c, err)
		} else {
			common.ApiError(c, err)
		}
		return
	}
	// 出于安全考虑只记录被修改的配置项名称，不记录配置值（可能含密钥等敏感信息）。
	for _, update := range updates {
		recordManageAudit(c, "option.update", map[string]any{"key": update.Key})
	}
	if holdSignIns && !alreadyHeld {
		recordManageAudit(c, "option.update", map[string]any{"key": model.PrivilegedSignInReviewOptionKey})
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
}
