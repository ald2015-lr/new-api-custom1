package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/oauth"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/console_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/semaphore"
)

func TestStatus(c *gin.Context) {
	err := model.PingDB()
	if err != nil {
		writeAccountStatusError(c, http.StatusServiceUnavailable, "Database connection failed")
		return
	}
	// 获取HTTP统计信息
	httpStats := middleware.GetStats()
	c.JSON(http.StatusOK, gin.H{
		"success":    true,
		"message":    "Server is running",
		"http_stats": httpStats,
	})
	return
}

func GetStatus(c *gin.Context) {
	// Sent without the option lock: a client that reads slowly, or not at all,
	// would hold it, and with the next change of a setting every request waits.
	payload, err := statusPayload()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
}

func statusPayload() ([]byte, error) {
	cs := console_setting.GetConsoleSetting()
	passkeySetting := system_setting.PasskeySettingsSnapshot()
	// GetFingerprintSetting takes the option lock itself.
	fp := operation_setting.GetFingerprintSetting()
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()

	legalSetting := system_setting.GetLegalSettings()

	data := gin.H{
		"version":                     common.Version,
		"start_time":                  common.StartTime,
		"email_verification":          common.EmailVerificationEnabled,
		"github_oauth":                common.GitHubOAuthEnabled,
		"github_client_id":            common.GitHubClientId,
		"discord_oauth":               system_setting.GetDiscordSettings().Enabled,
		"discord_client_id":           system_setting.GetDiscordSettings().ClientId,
		"linuxdo_oauth":               common.LinuxDOOAuthEnabled,
		"linuxdo_client_id":           common.LinuxDOClientId,
		"linuxdo_minimum_trust_level": common.LinuxDOMinimumTrustLevel,
		"telegram_oauth":              common.TelegramOAuthEnabled,
		"telegram_oauth_configured":   oauth.TelegramConfigurationError() == nil,
		"telegram_bot_name":           common.TelegramBotName,
		"theme":                       "default",
		"system_name":                 common.SystemName,
		"logo":                        common.Logo,
		"footer_html":                 common.Footer,
		"wechat_qrcode":               common.WeChatAccountQRCodeImageURL,
		"wechat_login":                common.WeChatAuthEnabled,
		"server_address":              system_setting.ServerAddress,
		"turnstile_check":             common.TurnstileCheckEnabled,
		"turnstile_site_key":          common.TurnstileSiteKey,
		"register_captcha":            common.RegisterCaptchaEnabled,
		"email_qq_numeric_only":       common.EmailQQNumericOnlyEnabled,
		"password_reset_captcha":      common.PasswordResetCaptchaEnabled,
		"login_captcha":               common.LoginCaptchaEnabled,
		"docs_link":                   operation_setting.GetGeneralSetting().DocsLink,
		"quota_per_unit":              common.QuotaPerUnit,
		// 兼容旧前端：保留 display_in_currency，同时提供新的 quota_display_type
		"display_in_currency":           operation_setting.IsCurrencyDisplay(),
		"quota_display_type":            operation_setting.GetQuotaDisplayType(),
		"custom_currency_symbol":        operation_setting.GetGeneralSetting().CustomCurrencySymbol,
		"custom_currency_exchange_rate": operation_setting.GetGeneralSetting().CustomCurrencyExchangeRate,
		// Seconds between two reset emails for one address; 0 while the limit is off.
		"password_reset_email_cooldown": middleware.PasswordResetEmailCooldownSeconds(),
		"enable_batch_update":           common.BatchUpdateEnabled,
		"enable_drawing":                common.DrawingEnabled,
		"enable_task":                   common.TaskEnabled,
		"enable_data_export":            common.DataExportEnabled,
		"data_export_default_time":      common.DataExportDefaultTime,
		"default_collapse_sidebar":      common.DefaultCollapseSidebar,
		"mj_notify_enabled":             setting.MjNotifyEnabled,
		"chats":                         setting.Chats,
		"demo_site_enabled":             operation_setting.DemoSiteEnabled,
		"self_use_mode_enabled":         operation_setting.SelfUseModeEnabled,
		"register_enabled":              common.RegisterEnabled,
		"password_login_enabled":        common.PasswordLoginEnabled,
		"password_register_enabled":     common.PasswordRegisterEnabled,
		"default_use_auto_group":        setting.DefaultUseAutoGroup,

		"password_login_encryption_enabled": common.PasswordLoginEncryptionEnabled,

		// Minutes a reset link works after it is sent (fork).
		"password_reset_link_valid_minutes": passwordResetLinkValidMinutes(),

		"usd_exchange_rate": operation_setting.USDExchangeRate,
		"price":             operation_setting.Price,
		"stripe_unit_price": setting.StripeUnitPrice,

		// 面板启用开关
		"api_info_enabled":      cs.ApiInfoEnabled,
		"uptime_kuma_enabled":   cs.UptimeKumaEnabled,
		"announcements_enabled": cs.AnnouncementsEnabled,
		"faq_enabled":           cs.FAQEnabled,

		// 模块管理配置
		"HeaderNavModules":    common.OptionMap["HeaderNavModules"],
		"SidebarModulesAdmin": common.OptionMap["SidebarModulesAdmin"],

		"oidc_enabled":                system_setting.GetOIDCSettings().Enabled,
		"oidc_client_id":              system_setting.GetOIDCSettings().ClientId,
		"oidc_authorization_endpoint": system_setting.GetOIDCSettings().AuthorizationEndpoint,
		"oidc_display_name":           system_setting.GetOIDCSettings().GetEffectiveDisplayName(),
		"passkey_login":               passkeySetting.Enabled,
		"passkey_display_name":        passkeySetting.RPDisplayName,
		"passkey_rp_id":               passkeySetting.EffectiveRPID(),
		"passkey_rp_ids":              passkeySetting.RelyingPartyIDs(),
		"passkey_allow_insecure":      passkeySetting.AllowInsecureOrigin,
		"passkey_user_verification":   passkeySetting.UserVerification,
		"passkey_attachment":          passkeySetting.AttachmentPreference,
		"setup":                       constant.Setup,
		"user_agreement_enabled":      legalSetting.UserAgreement != "",
		"privacy_policy_enabled":      legalSetting.PrivacyPolicy != "",
		"checkin_enabled":             operation_setting.GetCheckinSetting().Enabled,
		"empty_refund_enabled":        operation_setting.GetEmptyRefundSetting().Active(),
		"log_export_enabled":          operation_setting.GetLogSetting().UserExportEnabled,
		"log_max_range_days":          operation_setting.GetLogSetting().MaxRangeDays,
		"quota_remind_enabled":        common.QuotaRemindEnabled,
		"quota_remind_threshold":      common.QuotaRemindThreshold,
		// The model status page is open to signed-in users (root always).
		"fingerprint_public_status_enabled": fp.Enabled && fp.PublicStatusEnabled,
	}

	// 根据启用状态注入可选内容
	if cs.ApiInfoEnabled {
		data["api_info"] = console_setting.GetApiInfo()
	}
	if cs.AnnouncementsEnabled {
		data["announcements"] = console_setting.GetAnnouncements()
	}
	if cs.FAQEnabled {
		data["faq"] = console_setting.GetFAQ()
	}
	// The popup descriptor is the same for every visitor; the client fetches
	// the text from /api/notice/popup. GET /api/notice/popup/state answers the
	// same value.
	if popup := liveNoticePopup(cs, common.OptionMap["Notice"]); popup != nil {
		data["notice_popup"] = popup.state()
	}
	// The banner notice, sent only while it shows.
	if banner := cs.LiveBanner(); banner != "" {
		data["banner"] = banner
	}

	// Add enabled custom OAuth providers
	customProviders := oauth.GetEnabledCustomProviders()
	if len(customProviders) > 0 {
		type CustomOAuthInfo struct {
			Id                    int    `json:"id"`
			Name                  string `json:"name"`
			Slug                  string `json:"slug"`
			Icon                  string `json:"icon"`
			ClientId              string `json:"client_id"`
			AuthorizationEndpoint string `json:"authorization_endpoint"`
			Scopes                string `json:"scopes"`
		}
		providersInfo := make([]CustomOAuthInfo, 0, len(customProviders))
		for _, p := range customProviders {
			config := p.GetConfig()
			providersInfo = append(providersInfo, CustomOAuthInfo{
				Id:                    config.Id,
				Name:                  config.Name,
				Slug:                  config.Slug,
				Icon:                  config.Icon,
				ClientId:              config.ClientId,
				AuthorizationEndpoint: config.AuthorizationEndpoint,
				Scopes:                config.Scopes,
			})
		}
		data["custom_oauth_providers"] = providersInfo
	}

	return common.Marshal(gin.H{
		"success": true,
		"message": "",
		"data":    data,
	})
}

func GetNotice(c *gin.Context) {
	common.OptionMapRWMutex.RLock()
	notice := common.OptionMap["Notice"]
	common.OptionMapRWMutex.RUnlock()
	serveRevalidatedJSON(c, notice)
}

func GetAbout(c *gin.Context) {
	common.OptionMapRWMutex.RLock()
	about := common.OptionMap["About"]
	common.OptionMapRWMutex.RUnlock()
	serveRevalidatedJSON(c, about)
}

func GetUserAgreement(c *gin.Context) {
	serveRevalidatedJSON(c, system_setting.GetLegalSettings().UserAgreement)
}

func GetPrivacyPolicy(c *gin.Context) {
	serveRevalidatedJSON(c, system_setting.GetLegalSettings().PrivacyPolicy)
}

func GetMidjourney(c *gin.Context) {
	common.OptionMapRWMutex.RLock()
	midjourney := common.OptionMap["Midjourney"]
	common.OptionMapRWMutex.RUnlock()
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    midjourney,
	})
}

func GetHomePageContent(c *gin.Context) {
	common.OptionMapRWMutex.RLock()
	homePageContent := common.OptionMap["HomePageContent"]
	common.OptionMapRWMutex.RUnlock()
	serveRevalidatedJSON(c, homePageContent)
}

// GetRegisterCaptcha issues a single-use image captcha for the sign-up,
// sign-in and forgot password pages. It is served whether or not the captcha is required, so the page never
// depends on a cached status to fetch one.
func GetRegisterCaptcha(c *gin.Context) {
	captcha, err := service.NewCaptcha()
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("failed to issue a captcha: %v", err))
		common.ApiErrorT(c, "Please try again later.")
		return
	}
	common.ApiSuccess(c, captcha)
}

// Limit anonymous email work independently of the per-IP request limits.
const maxAccountEmails = 32

var accountEmailSlots = semaphore.NewWeighted(maxAccountEmails)

// WaitForAccountEmails drains accepted work after HTTP shutdown, before the DB closes.
func WaitForAccountEmails(ctx context.Context) error {
	if err := accountEmailSlots.Acquire(ctx, maxAccountEmails); err != nil {
		return err
	}
	accountEmailSlots.Release(maxAccountEmails)
	return nil
}

// takeAccountEmailSlot reserves the slot that dispatchAccountEmail uses, or
// answers that the server is busy.
func takeAccountEmailSlot(c *gin.Context) bool {
	if accountEmailSlots.TryAcquire(1) {
		return true
	}
	common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Please try again later."))
	return false
}

// dispatchAccountEmail keeps both the account lookup and the provider latency
// out of the HTTP response. deliver must not touch c or its request: Gin
// reuses the context as soon as the request is answered.
func dispatchAccountEmail(c *gin.Context, deliver func(ctx context.Context)) {
	ctx, requestID := context.WithoutCancel(c.Request.Context()), c.GetString(common.RequestIdKey)
	go func() {
		defer accountEmailSlots.Release(1)
		defer func() {
			if recover() != nil {
				common.SysError(common.LogText("Account email worker panicked (request %s)", requestID))
			}
		}()
		deliver(ctx)
	}()
	c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
}

// SendEmailVerification mails a registration code. The code only serves
// password registration with email verification, so it is refused while
// registration is closed (with Register's messages) and while email
// verification is off (Register then reads no code, and the web sign-up page
// asks for none). The answer never tells whether the address has an account.
func SendEmailVerification(c *gin.Context) {
	requireEmail, err := passwordRegistrationPolicy()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !requireEmail {
		common.ApiErrorT(c, "Email verification for registration is disabled")
		return
	}
	email, err := service.ValidateAccountEmail(c.Query("email"))
	if err != nil {
		writeSecurityOperationError(c, err)
		return
	}
	lang, requestID := i18n.StatedLang(c), c.GetString(common.RequestIdKey)
	if takeAccountEmailSlot(c) {
		dispatchAccountEmail(c, func(context.Context) { deliverRegistrationEmail(email, lang, requestID) })
	}
}

func deliverRegistrationEmail(email, lang, requestID string) {
	count, err := model.CountUsersByEmail(email)
	if err != nil {
		common.SysError(common.LogText("Registration email lookup failed (request %s): %v", requestID, err))
		return
	}
	if count > 0 {
		return
	}
	// Registration may have closed while the lookup was in flight.
	if requireEmail, err := passwordRegistrationPolicy(); err != nil || !requireEmail {
		return
	}
	common.OptionMapRWMutex.RLock()
	systemName := map[string]any{"SystemName": common.SystemName}
	common.OptionMapRWMutex.RUnlock()
	code := common.GenerateVerificationCode(model.RegistrationCodeLength)
	subject := i18n.Translate(lang, i18n.MsgEmailVerificationSubject, systemName)
	content := fmt.Sprintf("<p>%s</p><p>%s</p><p>%s</p>",
		i18n.Translate(lang, i18n.MsgEmailVerificationGreeting, systemName),
		i18n.Translate(lang, i18n.MsgEmailVerificationCode, map[string]any{"Code": code}),
		i18n.Translate(lang, i18n.MsgEmailVerificationValidity, map[string]any{"Minutes": common.VerificationValidMinutes}))
	if err := model.SaveRegistrationCode(email, code); err != nil {
		common.SysError(common.LogText("Registration email delivery failed (request %s): %v", requestID, err))
		return
	}
	if err := common.SendEmail(subject, email, content); err != nil {
		// A later delivery may already have replaced this code, and a mail that
		// was handed over without an answer may still arrive with it.
		var unconfirmed *common.MailUnconfirmedError
		if !errors.As(err, &unconfirmed) {
			_, _ = model.ConsumeRegistrationCode(email, code)
		}
		// The answer does not tell the user, so the reason has to be here.
		common.SysError(common.LogText("Registration email delivery failed (request %s): %v", requestID, err))
	}
}

// SendPasswordResetEmail mails a reset link when the address belongs to an
// account. In order: the captcha (while PasswordResetCaptchaEnabled), the
// address, the per-email limit (while PasswordResetEmailLimitEnabled; every
// admitted request counts, registered or not), then, after the answer, the
// lookup and the mail.
// An admitted request answers success whether or not the address is
// registered. Every request writes one audit row with the outcome.
func SendPasswordResetEmail(c *gin.Context) {
	if !requirePasswordLogin(c) {
		return
	}
	email := model.NormalizeEmail(c.Query("email"))
	request := passwordResetRequest{email: email, origin: auditOrigin(c)}
	defer request.record(c)

	if common.PasswordResetCaptchaEnabled {
		if code := middleware.CheckRequestCaptcha(c); code != "" {
			middleware.WriteCaptchaRefusal(c, code)
			request.outcome, request.code = "captcha_failed", code
			return
		}
	}
	if err := common.Validate.Var(email, "required,email"); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		request.outcome = "invalid_email"
		return
	}
	// Reserved before the limit of the address, so that a request which finds
	// the server busy does not use it up.
	if !takeAccountEmailSlot(c) {
		request.outcome, request.detail = "send_failed", "busy"
		return
	}
	if refusal := middleware.TakePasswordResetEmail(c.Request.Context(), email); refusal != nil {
		accountEmailSlots.Release(1)
		writePasswordResetLimited(c, refusal)
		request.outcome, request.code, request.waitSeconds = "cooldown", refusal.Code, refusal.WaitSeconds
		if refusal.Code == middleware.PasswordResetEmailDailyLimitCode {
			request.outcome = "daily_limit"
		}
		return
	}
	accepted := request // the worker writes the audit row of an admitted request
	accepted.lang, accepted.host = i18n.StatedLang(c), c.Request.Host
	accepted.origin.Status = http.StatusOK
	dispatchAccountEmail(c, func(ctx context.Context) { deliverPasswordResetEmail(ctx, accepted) })
}

func deliverPasswordResetEmail(ctx context.Context, request passwordResetRequest) {
	defer request.record(nil)
	user, err := model.GetUniqueUserByEmail(request.email)
	common.OptionMapRWMutex.RLock()
	enabled := common.PasswordLoginEnabled
	common.OptionMapRWMutex.RUnlock()
	switch {
	case err == nil && model.NormalizeEmail(user.Email) != request.email:
		// GetUniqueUserByEmail only returns the account whose stored address
		// is this one; anything else gets no mail.
		logger.LogWarn(ctx, common.LogText("skip password reset email for %s: the stored address differs", request.email))
		request.outcome, request.detail = "send_failed", "lookup_error"
	case err == nil && !enabled:
		// Password login may have been turned off while the lookup was in flight.
		request.user, request.outcome, request.detail = user, "send_failed", "password_login_off"
	case err == nil && privilegedSignInPaused(user):
		// No mail to an administrator or root while root has not reviewed
		// the mail and sign-in settings; the answer is the usual success.
		request.user, request.outcome = user, "privileged_review_required"
	case err == nil:
		// The link is stored for the account and mailed to the address on file.
		sendPasswordResetLink(ctx, user, &request)
	case errors.Is(err, model.ErrEmailNotFound):
		request.outcome = "not_registered"
	default:
		logger.LogWarn(ctx, common.LogText("skip password reset email for %s: %s", request.email, err.Error()))
		request.outcome, request.detail = "send_failed", "lookup_error"
		if errors.Is(err, model.ErrEmailAmbiguous) {
			request.detail = "email_ambiguous"
		}
	}
}

type PasswordResetRequest struct {
	Email string `json:"email"`
	Token string `json:"token"`
}

// ResetPassword completes a reset through the email link
// (redeemPasswordResetLink in password_reset_link.go).
func ResetPassword(c *gin.Context) {
	if !requirePasswordLogin(c) {
		return
	}
	redeemPasswordResetLink(c)
}
