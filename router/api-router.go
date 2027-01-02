package router

import (
	"net/http"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service/authz"

	// Import oauth package to register providers via init()
	_ "github.com/QuantumNous/new-api/oauth"

	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
)

// registerDashboardWrite keeps existing clients on the same handler chain as
// consoles behind CDNs that forward POST but reject PATCH or DELETE.
func registerDashboardWrite(group *gin.RouterGroup, method, path, postPath string, handlers ...gin.HandlerFunc) {
	middleware.DeclareDashboardPostAlias(method, joinPaths(group.BasePath(), path), joinPaths(group.BasePath(), postPath))
	group.Handle(method, path, handlers...)
	group.POST(postPath, handlers...)
}

// handlePermissionWrite is registerDashboardWrite for a Casbin-guarded route:
// the POST route takes the permission, the token scope and the audit action of
// the original.
func handlePermissionWrite(group *gin.RouterGroup, method, path, postPath string, permission authz.Permission, handlers ...gin.HandlerFunc) {
	handlePermissionRoute(group, method, path, permission, handlers...)
	middleware.DeclareDashboardPostAlias(method, joinPaths(group.BasePath(), path), joinPaths(group.BasePath(), postPath))
	group.POST(postPath, append([]gin.HandlerFunc{middleware.RequirePermission(permission)}, handlers...)...)
}

func handlePermissionRoutes(group *gin.RouterGroup, routes []permissionRoute) {
	for _, route := range routes {
		if route.postPath == "" {
			handlePermissionRoute(group, route.method, route.path, route.permission, route.handler)
			continue
		}
		handlePermissionWrite(group, route.method, route.path, route.postPath, route.permission, route.handler)
	}
}

func SetApiRouter(router *gin.Engine) {
	apiRouter := router.Group("/api")
	apiRouter.Use(middleware.RouteTag("api"))
	// Images are compressed already; v0.0.6's default list lacks .webp.
	apiRouter.Use(gzip.Gzip(gzip.DefaultCompression, gzip.WithExcludedExtensions([]string{".png", ".gif", ".jpeg", ".jpg", ".webp"})))
	// After gzip, which writes "Vary: Accept-Encoding" before the handlers run.
	apiRouter.Use(middleware.NoSharedCache())
	apiRouter.Use(middleware.AccessTokenAudit())
	apiRouter.Use(middleware.BodyStorageCleanup()) // 清理请求体存储
	apiRouter.Use(middleware.GlobalAPIRateLimit())
	anonymousRequestBodyLimit := middleware.AnonymousRequestBodyLimit()
	{
		apiRouter.GET("/setup", controller.GetSetup)
		apiRouter.POST("/setup", anonymousRequestBodyLimit, controller.PostSetup)
		apiRouter.GET("/status", controller.GetStatus)
		apiRouter.GET("/uptime/status", controller.GetUptimeKumaStatus)
		apiRouter.GET("/models", middleware.UserAuth(), controller.DashboardListModels)
		apiRouter.GET("/status/test", middleware.AdminAuth(), controller.TestStatus)
		apiRouter.GET("/notice", controller.GetNotice)
		apiRouter.GET("/notice/popup", controller.GetNoticePopup)
		apiRouter.GET("/notice/popup/state", controller.GetNoticePopupState)
		apiRouter.GET("/notice/image/:name", controller.GetNoticeImage)
		apiRouter.GET("/user-agreement", controller.GetUserAgreement)
		apiRouter.GET("/privacy-policy", controller.GetPrivacyPolicy)
		apiRouter.GET("/about", controller.GetAbout)
		//apiRouter.GET("/midjourney", controller.GetMidjourney)
		apiRouter.GET("/home_page_content", controller.GetHomePageContent)
		apiRouter.GET("/pricing", middleware.DisableCache(), middleware.HeaderNavModuleAuth("pricing"), controller.GetPricing)
		perfMetricsRoute := apiRouter.Group("/perf-metrics")
		perfMetricsRoute.Use(middleware.DisableCache(), middleware.HeaderNavModulePublicOrUserAuth("pricing"))
		{
			perfMetricsRoute.GET("/summary", controller.GetPerfMetricsSummary)
			perfMetricsRoute.GET("", controller.GetPerfMetrics)
		}
		// The pricing page's one-click check tests a model's channels, so it
		// takes the channel test's permission.
		handlePermissionRoute(apiRouter.Group("/perf-metrics", middleware.DisableCache(), middleware.AdminAuth()),
			http.MethodPost, "/probe", authz.ChannelOperate, controller.ProbePerfMetricsModel)
		apiRouter.GET("/rankings", middleware.HeaderNavModuleAuth("rankings"), controller.GetRankings)
		apiRouter.GET("/captcha", middleware.CaptchaRateLimit(), middleware.DisableCache(), controller.GetRegisterCaptcha)
		apiRouter.GET("/verification", middleware.DisableCache(), middleware.RegisterCodeRateLimit(), middleware.EmailVerificationRateLimit(), middleware.TurnstileCheck(), middleware.RegisterCaptchaCheck(false), controller.SendEmailVerification)
		apiRouter.GET("/reset_password", middleware.DisableCache(), middleware.CriticalRateLimit(), middleware.EmailVerificationRateLimit(), middleware.TurnstileCheck(), controller.SendPasswordResetEmail)
		apiRouter.POST("/user/reset", middleware.DisableCache(), middleware.CriticalRateLimit(), anonymousRequestBodyLimit, controller.ResetPassword)
		// OAuth routes - specific routes must come before :provider wildcard
		apiRouter.POST("/oauth/state", middleware.CriticalRateLimit(), middleware.DisableCache(), middleware.TryUserAuth(), anonymousRequestBodyLimit, controller.GenerateOAuthCode)
		apiRouter.POST("/oauth/email/bind/start", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("account-security"), middleware.EmailVerificationRateLimit(), middleware.DisableCache(), controller.EmailBindStart)
		apiRouter.POST("/oauth/email/bind/resend", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("account-security"), middleware.EmailVerificationRateLimit(), middleware.DisableCache(), controller.EmailBindResend)
		apiRouter.POST("/oauth/email/bind", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("account-security"), middleware.DisableCache(), controller.EmailBind)
		// WeChat uses its existing authorization-code service.
		apiRouter.GET("/oauth/wechat", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.WeChatAuth)
		apiRouter.POST("/oauth/wechat/bind", middleware.UserAuth(), middleware.CriticalRateLimit(), controller.WeChatBind)
		apiRouter.GET("/oauth/telegram/login", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		apiRouter.POST("/oauth/telegram/bind/start", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		apiRouter.GET("/oauth/telegram/bind/:flow_token", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		// Standard OAuth providers (GitHub, Discord, OIDC, LinuxDO, Telegram) - unified route
		apiRouter.GET("/oauth/:provider", middleware.CriticalRateLimit(), middleware.DisableCache(), middleware.TryUserAuth(), controller.HandleOAuth)
		apiRouter.GET("/ratio_config", middleware.CriticalRateLimit(), controller.GetRatioConfig)

		apiRouter.POST("/stripe/webhook", anonymousRequestBodyLimit, controller.StripeWebhook)
		apiRouter.POST("/creem/webhook", anonymousRequestBodyLimit, controller.CreemWebhook)
		apiRouter.POST("/waffo/webhook", anonymousRequestBodyLimit, controller.WaffoWebhook)
		// :env separates test vs prod URLs so the operator can register each
		// in Pancake's matching webhook slot; handler enforces env match.
		apiRouter.POST("/waffo-pancake/webhook/:env", anonymousRequestBodyLimit, controller.WaffoPancakeWebhook)

		// Universal secure verification routes
		apiRouter.GET("/verify/methods", middleware.UserAuth(), middleware.DisableCache(), controller.GetVerificationMethods)
		apiRouter.POST("/verify", middleware.UserAuth(), middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.UniversalVerify)
		// No critical rate limit: it checks no secret that could be guessed, and
		// the administrator performs many operations on one verification.
		apiRouter.POST("/verify/session", middleware.UserAuth(), middleware.DisableCache(), controller.VerifyRecentSession)

		userRoute := apiRouter.Group("/user")
		{
			userRoute.POST("/auth/refresh", middleware.SessionCookieOriginGuard(), middleware.AuthRefreshRateLimit(), middleware.DisableCache(), controller.RefreshAuth)
			userRoute.POST("/auth/logout", middleware.SessionCookieOriginGuard(), middleware.CriticalRateLimit(), middleware.DisableCache(), controller.AuthLogout)
			userRoute.POST("/register", middleware.RegisterAttemptRateLimit(), middleware.CriticalRateLimit(), anonymousRequestBodyLimit, middleware.TurnstileCheck(), middleware.RegisterCaptchaCheck(true), controller.Register)
			userRoute.GET("/login/encryption-key", middleware.DisableCache(), controller.GetPasswordEncryptionKey)
			userRoute.POST("/login", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, middleware.TurnstileCheck(), controller.Login)
			userRoute.POST("/login/2fa", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.Verify2FALogin)
			userRoute.POST("/login/verify", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.VerifyLogin)
			userRoute.POST("/login/email/send", middleware.LoginEmailRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.SendLoginEmailCode)
			userRoute.POST("/login/email/verify", middleware.LoginEmailRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.VerifyLoginEmailCode)
			userRoute.POST("/login/passkey/begin", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.LoginPasskeyBegin)
			userRoute.POST("/login/passkey/finish", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.LoginPasskeyFinish)
			userRoute.POST("/passkey/login/begin", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PasskeyLoginBegin)
			userRoute.POST("/passkey/login/finish", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PasskeyLoginFinish)
			//userRoute.POST("/tokenlog", middleware.CriticalRateLimit(), controller.TokenLog)
			userRoute.POST("/epay/notify", anonymousRequestBodyLimit, controller.EpayNotify)
			userRoute.GET("/epay/notify", controller.EpayNotify)
			userRoute.POST("/epay/return", anonymousRequestBodyLimit, controller.EpayReturn)
			userRoute.GET("/epay/return", controller.EpayReturn)
			userRoute.GET("/groups", controller.GetUserGroups)

			selfRoute := userRoute.Group("/")
			selfRoute.Use(middleware.DisableCache(), middleware.UserAuth())
			{
				selfRoute.GET("/sessions", middleware.DisableCache(), controller.GetLoginSessions)
				registerDashboardWrite(selfRoute, http.MethodDelete, "/sessions/:sid", "/sessions/:sid/revoke", middleware.DisableCache(), controller.DeleteLoginSession)
				selfRoute.POST("/sessions/revoke-others", middleware.DisableCache(), controller.RevokeOtherLoginSessions)
				selfRoute.GET("/self/groups", controller.GetUserGroups)
				selfRoute.GET("/self", controller.GetSelf)
				selfRoute.GET("/models", controller.GetUserModels)
				selfRoute.PUT("/self", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.UpdateSelf)
				registerDashboardWrite(selfRoute, http.MethodDelete, "/self", "/self/close", middleware.DisableCache(), controller.DeleteSelf)
				accessTokenRoute := selfRoute.Group("/access_tokens")
				accessTokenRoute.Use(middleware.DisableCache())
				{
					accessTokenRoute.GET("", controller.ListAccessTokens)
					accessTokenRoute.GET("/catalog", controller.GetAccessTokenCatalog)
					accessTokenRoute.GET("/scopes", controller.GetAccessTokenScopes)
					accessTokenRoute.POST("", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.CreateAccessToken)
					registerDashboardWrite(accessTokenRoute, http.MethodPatch, "/:id", "/:id/update", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.UpdateAccessToken)
					registerDashboardWrite(accessTokenRoute, http.MethodDelete, "/:id", "/:id/delete", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.DeleteAccessToken)
					registerDashboardWrite(accessTokenRoute, http.MethodDelete, "/legacy", "/legacy/revoke", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.RevokeLegacyAccessToken)
				}
				selfRoute.GET("/passkey", controller.PasskeyStatus)
				selfRoute.POST("/passkey/register/begin", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyRegisterBegin)
				selfRoute.POST("/passkey/register/finish", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyRegisterFinish)
				selfRoute.POST("/passkey/verify/begin", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyVerifyBegin)
				selfRoute.POST("/passkey/verify/finish", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyVerifyFinish)
				registerDashboardWrite(selfRoute, http.MethodDelete, "/passkey", "/passkey/remove", middleware.DisableCache(), controller.PasskeyDelete)
				selfRoute.GET("/aff", controller.GetAffCode)
				selfRoute.GET("/topup/info", controller.GetTopUpInfo)
				selfRoute.GET("/topup/self", controller.GetUserTopUps)
				selfRoute.POST("/topup", middleware.CriticalRateLimit(), controller.TopUp)
				selfRoute.POST("/pay", middleware.CriticalRateLimit(), controller.RequestEpay)
				selfRoute.POST("/amount", controller.RequestAmount)
				selfRoute.POST("/stripe/pay", middleware.CriticalRateLimit(), controller.RequestStripePay)
				selfRoute.POST("/stripe/amount", controller.RequestStripeAmount)
				selfRoute.POST("/creem/pay", middleware.CriticalRateLimit(), controller.RequestCreemPay)
				selfRoute.POST("/waffo/amount", controller.RequestWaffoAmount)
				selfRoute.POST("/waffo/pay", middleware.CriticalRateLimit(), controller.RequestWaffoPay)
				selfRoute.POST("/waffo-pancake/amount", controller.RequestWaffoPancakeAmount)
				selfRoute.POST("/waffo-pancake/pay", middleware.CriticalRateLimit(), controller.RequestWaffoPancakePay)
				selfRoute.POST("/aff_transfer", middleware.UserCriticalRateLimit("aff-transfer"), controller.TransferAffQuota)
				selfRoute.PUT("/setting", controller.UpdateUserSetting)
				selfRoute.POST("/notice_popup/ack", controller.AcknowledgeNoticePopup)

				// 2FA routes
				selfRoute.GET("/2fa/status", controller.Get2FAStatus)
				selfRoute.POST("/2fa/setup", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.Setup2FA)
				selfRoute.POST("/2fa/enable", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.Enable2FA)
				selfRoute.POST("/2fa/disable", middleware.DisableCache(), controller.Disable2FA)
				selfRoute.POST("/2fa/backup_codes", middleware.DisableCache(), controller.RegenerateBackupCodes)

				// Check-in routes
				selfRoute.GET("/checkin", controller.GetCheckinStatus)
				selfRoute.POST("/checkin", middleware.TurnstileCheck(), controller.DoCheckin)
				selfRoute.GET("/bonus", controller.GetSelfBonus)

				// Empty response refund routes
				selfRoute.GET("/empty_refund", controller.GetEmptyRefundSummary)
				selfRoute.GET("/empty_refund/scan", middleware.UserCriticalRateLimit("empty-refund"), controller.ScanEmptyRefund)
				selfRoute.POST("/empty_refund", middleware.UserCriticalRateLimit("empty-refund"), controller.CreateEmptyRefund)
				selfRoute.GET("/empty_refund/history", controller.ListSelfEmptyRefunds)
				selfRoute.GET("/empty_refund/history/:id", controller.ListSelfEmptyRefundLogs)

				// Custom OAuth bindings
				selfRoute.GET("/oauth/bindings", controller.GetUserOAuthBindings)
				registerDashboardWrite(selfRoute, http.MethodDelete, "/oauth/bindings/:provider_id", "/oauth/bindings/:provider_id/unbind", controller.UnbindCustomOAuth)
			}

			adminRoute := userRoute.Group("/")
			adminRoute.Use(middleware.AdminAuth())
			{
				adminRoute.GET("/", controller.GetAllUsers)
				handlePermissionRoute(adminRoute, http.MethodGet, "/topup", authz.BillingRead, controller.GetAllTopUps)
				handlePermissionRoute(adminRoute, http.MethodPost, "/topup/complete", authz.BillingWrite, controller.AdminCompleteTopUp)
				adminRoute.GET("/search", controller.SearchUsers)
				adminRoute.GET("/:id/oauth/bindings", controller.GetUserOAuthBindingsByAdmin)
				registerDashboardWrite(adminRoute, http.MethodDelete, "/:id/oauth/bindings/:provider_id", "/:id/oauth/bindings/:provider_id/unbind", controller.UnbindCustomOAuthByAdmin)
				registerDashboardWrite(adminRoute, http.MethodDelete, "/:id/bindings/:binding_type", "/:id/bindings/:binding_type/clear", controller.AdminClearUserBinding)
				adminRoute.PUT("/:id/email", controller.AdminUpdateUserEmail)
				adminRoute.GET("/:id", controller.GetUser)
				adminRoute.POST("/", controller.CreateUser)
				adminRoute.POST("/manage", controller.ManageUser)
				adminRoute.POST("/manage/batch", controller.ManageUserBatch)
				adminRoute.PUT("/", controller.UpdateUser)
				registerDashboardWrite(adminRoute, http.MethodDelete, "/:id", "/:id/delete", controller.DeleteUser)
				registerDashboardWrite(adminRoute, http.MethodDelete, "/:id/reset_passkey", "/:id/reset_passkey", controller.AdminResetPasskey)

				// Admin 2FA routes
				adminRoute.GET("/2fa/stats", controller.Admin2FAStats)
				registerDashboardWrite(adminRoute, http.MethodDelete, "/:id/2fa", "/:id/2fa/disable", controller.AdminDisable2FA)

				// Invite abuse rule preview: it reveals who recharged.
				handlePermissionRoute(adminRoute, http.MethodGet, "/invite_abuse/preview", authz.BillingRead, controller.GetInviteAbusePreview)
			}
		}

		// From which addresses users call the API. This is for root alone and no
		// permission of the console.
		userIpRoute := apiRouter.Group("", middleware.DisableCache(), middleware.RootAuth())
		userIpRoute.GET("/user/:id/ips", controller.GetUserIps)
		userIpRoute.GET("/user_ips", controller.GetIpUsers)

		// What the users whom root switched the detailed logs on for sent, and the
		// answers. Administrators read them with request_detail:read; whose
		// requests are recorded, and the deletion, are for root alone.
		requestDetailRoute := apiRouter.Group("/request_details", middleware.DisableCache(), middleware.AdminAuth())
		handlePermissionRoutes(requestDetailRoute, requestDetailPermissionRoutes)
		requestDetailRootRoute := apiRouter.Group("/request_details/users", middleware.DisableCache(), middleware.RootAuth())
		requestDetailRootRoute.PUT("/:id", controller.UpdateRequestDetailUser)
		registerDashboardWrite(requestDetailRootRoute, http.MethodDelete, "/:id/records", "/:id/records/delete", controller.DeleteRequestDetails)

		// Subscription billing (plans, purchase, admin management)
		subscriptionRoute := apiRouter.Group("/subscription")
		subscriptionRoute.Use(middleware.UserAuth())
		{
			subscriptionRoute.GET("/plans", controller.GetSubscriptionPlans)
			subscriptionRoute.GET("/self", controller.GetSubscriptionSelf)
			subscriptionRoute.PUT("/self/preference", controller.UpdateSubscriptionPreference)
			subscriptionRoute.POST("/balance/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestBalancePay)
			subscriptionRoute.POST("/epay/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestEpay)
			subscriptionRoute.POST("/stripe/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestStripePay)
			subscriptionRoute.POST("/creem/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestCreemPay)
			subscriptionRoute.POST("/waffo-pancake/pay", middleware.CriticalRateLimit(), controller.SubscriptionRequestWaffoPancakePay)
		}
		subscriptionAdminRoute := apiRouter.Group("/subscription/admin")
		subscriptionAdminRoute.Use(middleware.AdminAuth())
		handlePermissionRoutes(subscriptionAdminRoute, subscriptionAdminPermissionRoutes)

		emptyRefundRoute := apiRouter.Group("/empty_refund")
		emptyRefundRoute.Use(middleware.AdminAuth())
		handlePermissionRoutes(emptyRefundRoute, emptyRefundPermissionRoutes)

		// Subscription payment callbacks (no auth)
		apiRouter.POST("/subscription/epay/notify", anonymousRequestBodyLimit, controller.SubscriptionEpayNotify)
		apiRouter.GET("/subscription/epay/notify", controller.SubscriptionEpayNotify)
		apiRouter.GET("/subscription/epay/return", controller.SubscriptionEpayReturn)
		apiRouter.POST("/subscription/epay/return", anonymousRequestBodyLimit, controller.SubscriptionEpayReturn)
		// System settings. Every route needs its permission (and declares it
		// as the access token scope); option keys are further checked by area
		// in controller/option.go. Pricing writes also need billing:write, so a
		// deputy admin cannot reprice through settings (Casbin only, the token
		// scope stays option:write).
		optionRoute := apiRouter.Group("/option")
		optionRoute.Use(middleware.AdminAuth())
		handlePermissionRoutes(optionRoute, optionPermissionRoutes)
		// GET and PUT /api/option/ also serve the Plugins and Model audit
		// pages, whose settings are option keys of their own area: they take
		// option, plugin or model_audit, and controller/option.go limits the
		// keys to the caller's areas. An access token still needs the option
		// scope for the route.
		middleware.DeclareAccessTokenPermissionRoute(http.MethodGet, "/api/option/", authz.OptionRead)
		optionRoute.GET("/", middleware.RequireAnyPermission(authz.OptionRead, authz.PluginRead, authz.ModelAuditRead), controller.GetOptions)
		middleware.DeclareAccessTokenPermissionRoute(http.MethodPut, "/api/option/", authz.OptionWrite)
		optionRoute.PUT("/", middleware.RequireAnyPermission(authz.OptionWrite, authz.PluginWrite, authz.ModelAuditWrite), controller.UpdateOption)
		handlePermissionRoute(optionRoute, http.MethodGet, "/client_ip", authz.OptionRead, middleware.DisableCache(), controller.GetClientIP)
		handlePermissionWrite(optionRoute, http.MethodPatch, "/model_pricing", "/model_pricing", authz.OptionWrite, middleware.RequirePermission(authz.BillingWrite), controller.UpdateModelPricingConfig)
		handlePermissionRoute(optionRoute, http.MethodPost, "/model_pricing/convert_all", authz.OptionWrite, middleware.RequirePermission(authz.BillingWrite), controller.ConvertAllModelPricing)
		handlePermissionRoute(optionRoute, http.MethodPost, "/rest_model_ratio", authz.OptionWrite, middleware.RequirePermission(authz.BillingWrite), controller.ResetModelRatio)
		// Session only (static access token rule); the handler refuses tokens too.
		optionRoute.POST("/payment_compliance", middleware.RequirePermission(authz.PaymentGatewayWrite), controller.ConfirmPaymentCompliance)

		// Custom OAuth provider management (system settings).
		customOAuthRoute := apiRouter.Group("/custom-oauth-provider")
		customOAuthRoute.Use(middleware.AdminAuth())
		handlePermissionRoutes(customOAuthRoute, customOAuthPermissionRoutes)
		performanceRoute := apiRouter.Group("/performance")
		performanceRoute.Use(middleware.AdminAuth())
		handlePermissionRoutes(performanceRoute, performancePermissionRoutes)
		ratioSyncRoute := apiRouter.Group("/ratio_sync")
		ratioSyncRoute.Use(middleware.AdminAuth())
		handlePermissionRoute(ratioSyncRoute, http.MethodGet, "/channels", authz.OptionRead, controller.GetSyncableChannels)
		handlePermissionRoute(ratioSyncRoute, http.MethodPost, "/fetch", authz.OptionWrite, controller.FetchUpstreamRatios)
		taskPluginRoute := apiRouter.Group("/plugin/task")
		taskPluginRoute.Use(middleware.AdminAuth())
		handlePermissionRoutes(taskPluginRoute, taskPluginPermissionRoutes)
		// Channel editors read the plugin options and request processing
		// instances to bind them (task_plugin:bind), and the Request
		// processing page reads them to manage the instances (plugin:read):
		// either permission opens them; instance configs need plugin:read.
		// Changing the instances is plugin management, as installing a
		// plugin is. An access token needs the task_plugin:bind scope.
		pluginReadRoute := apiRouter.Group("", middleware.AdminAuth())
		middleware.DeclareAccessTokenPermissionRoute(http.MethodGet, "/api/task_plugin_options", authz.TaskPluginBind)
		pluginReadRoute.GET("/task_plugin_options", middleware.RequireAnyPermission(authz.TaskPluginBind, authz.PluginRead), controller.GetTaskPluginOptions)
		middleware.DeclareAccessTokenPermissionRoute(http.MethodGet, "/api/request_plugin/instances", authz.TaskPluginBind)
		pluginReadRoute.GET("/request_plugin/instances", middleware.RequireAnyPermission(authz.TaskPluginBind, authz.PluginRead), controller.GetRequestPluginInstances)
		requestPluginRoute := apiRouter.Group("/request_plugin")
		requestPluginRoute.Use(middleware.AdminAuth())
		handlePermissionRoute(requestPluginRoute, http.MethodPut, "/instances", authz.PluginWrite, controller.UpdateRequestPluginInstances)
		handlePermissionRoute(requestPluginRoute, http.MethodPost, "/dry_run", authz.PluginWrite, controller.DryRunRequestPlugins)
		registerChannelRoutes(apiRouter)
		registerAuthzRoutes(apiRouter)
		tokenRoute := apiRouter.Group("/token")
		tokenRoute.Use(middleware.UserAuth())
		tokenRoute.Use(middleware.TokenOperationAudit())
		{
			tokenRoute.GET("/", controller.GetAllTokens)
			tokenRoute.GET("/search", middleware.SearchRateLimit(), controller.SearchTokens)
			tokenRoute.GET("/auto-groups", controller.GetTokenAutoGroups)
			tokenRoute.GET("/:id", controller.GetToken)
			tokenRoute.POST("/:id/key", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.GetTokenKey)
			tokenRoute.POST("/", controller.AddToken)
			tokenRoute.PUT("/", controller.UpdateToken)
			registerDashboardWrite(tokenRoute, http.MethodDelete, "/:id", "/:id/delete", controller.DeleteToken)
			tokenRoute.POST("/batch", controller.DeleteTokenBatch)
			tokenRoute.POST("/batch/keys", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.GetTokenKeysBatch)
		}

		usageRoute := apiRouter.Group("/usage")
		usageRoute.Use(middleware.CORS(), middleware.CriticalRateLimit())
		{
			tokenUsageRoute := usageRoute.Group("/token")
			tokenUsageRoute.Use(middleware.TokenAuthReadOnly())
			{
				tokenUsageRoute.GET("/", controller.GetTokenUsage)
			}
		}

		redemptionRoute := apiRouter.Group("/redemption")
		redemptionRoute.Use(middleware.AdminAuth())
		handlePermissionRoutes(redemptionRoute, redemptionPermissionRoutes)
		handlePermissionRoute(apiRouter.Group("", middleware.DisableCache(), middleware.AdminAuth()), http.MethodGet, "/audit", authz.AuditRead, controller.GetAuditLogs)
		apiRouter.GET("/audit/self", middleware.DisableCache(), middleware.UserAuth(), controller.GetAuditLogs)
		logRoute := apiRouter.Group("/log")
		logRoute.GET("/", middleware.AdminAuth(), controller.GetAllLogs)
		// The totals of all users need log_totals:read here and in the dashboard
		// (Casbin only, the token scope stays log:read).
		logRoute.GET("/stat", middleware.AdminPermissionAuth(authz.LogTotalsRead), controller.GetLogsStat)
		logRoute.GET("/self/stat", middleware.UserAuth(), controller.GetLogsSelfStat)
		logRoute.GET("/channel_affinity_usage_cache", middleware.AdminAuth(), controller.GetChannelAffinityUsageCacheStats)
		logRoute.GET("/search", middleware.AdminAuth(), controller.SearchAllLogs)
		logRoute.GET("/self", middleware.UserAuth(), controller.GetUserLogs)
		logRoute.GET("/export", middleware.AdminAuth(), controller.ExportAllLogs)
		logRoute.GET("/self/export", middleware.UserAuth(), controller.ExportUserLogs)
		logRoute.GET("/self/search", middleware.UserAuth(), middleware.SearchRateLimit(), controller.SearchUserLogs)

		// Log cleanup deletes usage logs, top-up rows included, so it also
		// needs billing:write (Casbin only, the token scope stays ops:write).
		systemTaskRoute := apiRouter.Group("/system-task")
		systemTaskRoute.Use(middleware.AdminAuth())
		handlePermissionRoute(systemTaskRoute, http.MethodPost, "/log-cleanup", authz.OpsWrite, middleware.RequirePermission(authz.BillingWrite), controller.CreateLogCleanupSystemTask)
		handlePermissionRoutes(systemTaskRoute, systemTaskPermissionRoutes)
		systemInfoRoute := apiRouter.Group("/system-info")
		systemInfoRoute.Use(middleware.AdminAuth())
		handlePermissionRoutes(systemInfoRoute, systemInfoPermissionRoutes)
		// Model fingerprint audit administration (reference sources, baseline
		// registration and its results): GET routes need model_audit:read,
		// writes model_audit:write. The session-only routes keep their static
		// access token rule and require the permission explicitly.
		fingerprintAdminRoute := apiRouter.Group("/fingerprints/admin")
		fingerprintAdminRoute.Use(middleware.AdminAuth(), controller.FingerprintConsoleWrites)
		handlePermissionRoutes(fingerprintAdminRoute, fingerprintAdminPermissionRoutes)
		for _, route := range fingerprintAdminSessionRoutes {
			fingerprintAdminRoute.Handle(route.method, route.path, middleware.RequirePermission(route.permission), route.handler)
		}
		// Read-only transparency log (dt §9.1): anonymous while the log is
		// public, admins with model_audit:read otherwise.
		fingerprintLogRoute := apiRouter.Group("/fingerprints/log")
		fingerprintLogRoute.Use(middleware.FingerprintPublicLog())
		{
			fingerprintLogRoute.GET("/checkpoint", controller.GetFingerprintLogCheckpoint)
			fingerprintLogRoute.GET("/checkpoints", controller.ListFingerprintLogCheckpoints)
			fingerprintLogRoute.GET("/checkpoints/:size", controller.GetFingerprintLogCheckpointBySize)
			fingerprintLogRoute.GET("/entries", controller.ListFingerprintLogEntries)
			fingerprintLogRoute.GET("/entries/:index", controller.GetFingerprintLogEntry)
			fingerprintLogRoute.GET("/proof/inclusion", controller.GetFingerprintLogInclusionProof)
			fingerprintLogRoute.GET("/proof/consistency", controller.GetFingerprintLogConsistencyProof)
			fingerprintLogRoute.GET("/anchors", controller.ListFingerprintLogAnchors)
			fingerprintLogRoute.GET("/anchors/:id/ots", controller.GetFingerprintLogAnchorOTS)
			fingerprintLogRoute.GET("/pubkeys", controller.GetFingerprintLogPubKeys)
		}
		// Model status summary: signed-in users while the page is open to
		// them, admins with model_audit:read always (FingerprintPublicStatus).
		apiRouter.GET("/fingerprints/models", middleware.DisableCache(), middleware.FingerprintPublicStatus(), controller.ListFingerprintPublicModels)

		dataRoute := apiRouter.Group("/data")
		dataRoute.GET("/perf-metrics/summary", middleware.DisableCache(), middleware.AdminAuth(), controller.GetDashboardPerfMetricsSummary)
		dataRoute.GET("/", middleware.AdminPermissionAuth(authz.LogTotalsRead), controller.GetAllQuotaDates)
		dataRoute.GET("/users", middleware.AdminPermissionAuth(authz.LogTotalsRead), controller.GetQuotaDatesByUser)
		dataRoute.GET("/self", middleware.UserAuth(), controller.GetUserQuotaDates)
		dataRoute.GET("/flow", middleware.AdminPermissionAuth(authz.LogTotalsRead), controller.GetAllFlowQuotaDates)
		dataRoute.GET("/flow/self", middleware.UserAuth(), controller.GetUserFlowQuotaDates)

		logRoute.Use(middleware.CORS(), middleware.CriticalRateLimit())
		{
			logRoute.GET("/token", middleware.TokenAuthReadOnly(), controller.GetLogByKey)
		}
		groupRoute := apiRouter.Group("/group")
		groupRoute.Use(middleware.AdminAuth())
		{
			groupRoute.GET("/", controller.GetGroups)
		}

		prefillGroupRoute := apiRouter.Group("/prefill_group")
		prefillGroupRoute.Use(middleware.AdminAuth())
		{
			prefillGroupRoute.GET("/", controller.GetPrefillGroups)
			prefillGroupRoute.POST("/", controller.CreatePrefillGroup)
			prefillGroupRoute.PUT("/", controller.UpdatePrefillGroup)
			registerDashboardWrite(prefillGroupRoute, http.MethodDelete, "/:id", "/:id/delete", controller.DeletePrefillGroup)
		}

		mjRoute := apiRouter.Group("/mj")
		mjRoute.GET("/self", middleware.UserAuth(), controller.GetUserMidjourney)
		mjRoute.GET("/", middleware.AdminAuth(), controller.GetAllMidjourney)

		taskRoute := apiRouter.Group("/task")
		{
			taskRoute.GET("/self", middleware.UserAuth(), controller.GetUserTask)
			taskRoute.GET("", middleware.AdminAuth(), controller.GetAllTask)
			taskRoute.GET("/:task_id/artifacts", middleware.UserAuth(), controller.GetDashboardTaskArtifacts)
		}

		vendorRoute := apiRouter.Group("/vendors")
		vendorRoute.Use(middleware.AdminAuth())
		{
			vendorRoute.POST("/operations/preview", controller.PreviewVendorOperation)
			vendorRoute.POST("/operations", controller.ApplyVendorOperation)
			vendorRoute.GET("/", controller.GetAllVendors)
			vendorRoute.GET("/search", controller.SearchVendors)
			vendorRoute.GET("/:id", controller.GetVendorMeta)
			vendorRoute.POST("/", controller.CreateVendorMeta)
			vendorRoute.PUT("/", controller.UpdateVendorMeta)
			registerDashboardWrite(vendorRoute, http.MethodDelete, "/:id", "/:id/delete", controller.DeleteVendorMeta)
		}

		modelsRoute := apiRouter.Group("/models")
		modelsRoute.Use(middleware.AdminAuth())
		{
			modelsRoute.GET("/sync_upstream/preview", controller.SyncUpstreamPreview)
			modelsRoute.POST("/sync_upstream", controller.SyncUpstreamModels)
			modelsRoute.POST("/delete", controller.BatchDeleteModelMeta)
			modelsRoute.GET("/missing", controller.GetMissingModels)
			modelsRoute.GET("/square_usage", controller.GetModelSquareUsage)
			modelsRoute.GET("/", controller.GetAllModelsMeta)
			modelsRoute.GET("/search", controller.SearchModelsMeta)
			modelsRoute.GET("/:id", controller.GetModelMeta)
			modelsRoute.POST("/", controller.CreateModelMeta)
			modelsRoute.PUT("/", controller.UpdateModelMeta)
			registerDashboardWrite(modelsRoute, http.MethodDelete, "/:id", "/:id/delete", controller.DeleteModelMeta)
		}

		// Deployments (model deployment management)
		deploymentsRoute := apiRouter.Group("/deployments")
		deploymentsRoute.Use(middleware.AdminAuth())
		{
			deploymentsRoute.GET("/settings", controller.GetModelDeploymentSettings)
			deploymentsRoute.POST("/settings/test-connection", controller.TestIoNetConnection)
			deploymentsRoute.GET("/", controller.GetAllDeployments)
			deploymentsRoute.GET("/search", controller.SearchDeployments)
			deploymentsRoute.POST("/test-connection", controller.TestIoNetConnection)
			deploymentsRoute.GET("/hardware-types", controller.GetHardwareTypes)
			deploymentsRoute.GET("/locations", controller.GetLocations)
			deploymentsRoute.GET("/available-replicas", controller.GetAvailableReplicas)
			deploymentsRoute.POST("/price-estimation", controller.GetPriceEstimation)
			deploymentsRoute.GET("/check-name", controller.CheckClusterNameAvailability)
			deploymentsRoute.POST("/", controller.CreateDeployment)

			deploymentsRoute.GET("/:id", controller.GetDeployment)
			deploymentsRoute.GET("/:id/logs", controller.GetDeploymentLogs)
			deploymentsRoute.GET("/:id/containers", controller.ListDeploymentContainers)
			deploymentsRoute.GET("/:id/containers/:container_id", controller.GetContainerDetails)
			deploymentsRoute.PUT("/:id", controller.UpdateDeployment)
			deploymentsRoute.PUT("/:id/name", controller.UpdateDeploymentName)
			deploymentsRoute.POST("/:id/extend", controller.ExtendDeployment)
			registerDashboardWrite(deploymentsRoute, http.MethodDelete, "/:id", "/:id/delete", controller.DeleteDeployment)
		}
	}
}

// subscriptionAdminPermissionRoutes manage plans and user subscriptions: plan
// prices, gateway product ids, purchases and free grants are recharge data.
var subscriptionAdminPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/plans", permission: authz.BillingRead, handler: controller.AdminListSubscriptionPlans},
	{method: http.MethodPost, path: "/plans", permission: authz.BillingWrite, handler: controller.AdminCreateSubscriptionPlan},
	{method: http.MethodPut, path: "/plans/:id", permission: authz.BillingWrite, handler: controller.AdminUpdateSubscriptionPlan},
	{method: http.MethodPatch, path: "/plans/:id", postPath: "/plans/:id/status", permission: authz.BillingWrite, handler: controller.AdminUpdateSubscriptionPlanStatus},
	{method: http.MethodPost, path: "/bind", permission: authz.BillingWrite, handler: controller.AdminBindSubscription},
	{method: http.MethodPost, path: "/plans/:id/subscriptions/reset", permission: authz.BillingWrite, handler: controller.AdminResetPlanSubscriptions},
	{method: http.MethodGet, path: "/users/:id/subscriptions", permission: authz.BillingRead, handler: controller.AdminListUserSubscriptions},
	{method: http.MethodPost, path: "/users/:id/subscriptions", permission: authz.BillingWrite, handler: controller.AdminCreateUserSubscription},
	{method: http.MethodPost, path: "/users/:id/subscriptions/reset", permission: authz.BillingWrite, handler: controller.AdminResetUserSubscriptionsByPlan},
	{method: http.MethodPost, path: "/user_subscriptions/:id/invalidate", permission: authz.BillingWrite, handler: controller.AdminInvalidateUserSubscription},
	{method: http.MethodDelete, path: "/user_subscriptions/:id", postPath: "/user_subscriptions/:id/delete", permission: authz.BillingWrite, handler: controller.AdminDeleteUserSubscription},
}

// redemptionPermissionRoutes manage redemption codes, which are spendable
// recharge secrets.
var redemptionPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/", permission: authz.RedemptionRead, handler: controller.GetAllRedemptions},
	{method: http.MethodGet, path: "/search", permission: authz.RedemptionRead, handler: controller.SearchRedemptions},
	{method: http.MethodGet, path: "/:id", permission: authz.RedemptionRead, handler: controller.GetRedemption},
	{method: http.MethodPost, path: "/", permission: authz.RedemptionWrite, handler: controller.AddRedemption},
	{method: http.MethodPost, path: "/batch", permission: authz.RedemptionWrite, handler: controller.DeleteRedemptionBatch},
	{method: http.MethodPut, path: "/", permission: authz.RedemptionWrite, handler: controller.UpdateRedemption},
	{method: http.MethodDelete, path: "/invalid", postPath: "/invalid/clear", permission: authz.RedemptionWrite, handler: controller.DeleteInvalidRedemption},
	{method: http.MethodDelete, path: "/:id", postPath: "/:id/delete", permission: authz.RedemptionWrite, handler: controller.DeleteRedemption},
}

// requestDetailPermissionRoutes read the recorded requests of users.
var requestDetailPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "", permission: authz.RequestDetailRead, handler: controller.ListRequestDetails},
	{method: http.MethodGet, path: "/users", permission: authz.RequestDetailRead, handler: controller.ListRequestDetailUsers},
	{method: http.MethodGet, path: "/by_request/:request_id", permission: authz.RequestDetailRead, handler: controller.GetRequestDetailByRequest},
	{method: http.MethodGet, path: "/:id", permission: authz.RequestDetailRead, handler: controller.GetRequestDetail},
}

// emptyRefundPermissionRoutes show and take back the refunds of requests
// without output.
var emptyRefundPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/", permission: authz.BillingRead, handler: controller.AdminListEmptyRefunds},
	{method: http.MethodGet, path: "/overview", permission: authz.BillingRead, handler: controller.AdminGetEmptyRefundOverview},
	{method: http.MethodGet, path: "/:id/logs", permission: authz.BillingRead, handler: controller.AdminListEmptyRefundLogs},
	{method: http.MethodPost, path: "/:id/revoke", permission: authz.BillingWrite, handler: controller.AdminRevokeEmptyRefund},
}

// optionPermissionRoutes manage system settings. The payment gateway routes
// need payment_gateway, which admins do not hold by default; the routes with
// extra middleware (client IP, pricing writes, the compliance confirmation)
// are registered next to the group.
var optionPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/request_policy", permission: authz.OptionRead, handler: controller.GetRequestPolicy},
	{method: http.MethodPatch, path: "/request_policy", postPath: "/request_policy", permission: authz.OptionWrite, handler: controller.UpdateRequestPolicy},
	{method: http.MethodPut, path: "/passkey/domains", permission: authz.OptionWrite, handler: controller.UpdatePasskeyDomains},
	{method: http.MethodPut, path: "/invite_abuse", permission: authz.OptionWrite, handler: controller.UpdateInviteAbuseOptions},
	{method: http.MethodPut, path: "/invite_commission", permission: authz.OptionWrite, handler: controller.UpdateInviteCommissionOptions},
	{method: http.MethodPut, path: "/empty_refund", permission: authz.OptionWrite, handler: controller.UpdateEmptyRefundOptions},
	{method: http.MethodPut, path: "/model_square", permission: authz.OptionWrite, handler: controller.UpdateModelSquareOptions},
	{method: http.MethodPost, path: "/notice/popup", permission: authz.OptionWrite, handler: controller.PublishNoticePopup},
	{method: http.MethodPost, path: "/notice/image", permission: authz.OptionWrite, handler: controller.UploadNoticeImage},
	{method: http.MethodGet, path: "/model_pricing", permission: authz.OptionRead, handler: controller.GetModelPricingConfig},
	{method: http.MethodGet, path: "/model_pricing/issues", permission: authz.OptionRead, handler: controller.GetModelPricingIssues},
	{method: http.MethodPost, path: "/model_pricing/convert", permission: authz.OptionRead, handler: controller.PreviewModelPricingConversion},
	{method: http.MethodPost, path: "/model_pricing/preview", permission: authz.OptionRead, handler: controller.PreviewModelPricing},
	{method: http.MethodPost, path: "/model_pricing/check", permission: authz.OptionRead, handler: controller.CheckModelPricingConfig},
	{method: http.MethodGet, path: "/channel_affinity_cache", permission: authz.OptionRead, handler: controller.GetChannelAffinityCacheStats},
	{method: http.MethodDelete, path: "/channel_affinity_cache", postPath: "/channel_affinity_cache/clear", permission: authz.OptionWrite, handler: controller.ClearChannelAffinityCache},
	{method: http.MethodPost, path: "/waffo-pancake/catalog", permission: authz.PaymentGatewayRead, handler: controller.ListWaffoPancakeCatalog},
	{method: http.MethodPost, path: "/waffo-pancake/pair", permission: authz.PaymentGatewayWrite, handler: controller.CreateWaffoPancakePair},
	{method: http.MethodPost, path: "/waffo-pancake/save", permission: authz.PaymentGatewayWrite, handler: controller.SaveWaffoPancake},
	{method: http.MethodPost, path: "/waffo-pancake/subscription-product", permission: authz.PaymentGatewayWrite, handler: controller.CreateWaffoPancakeSubscriptionProduct},
	{method: http.MethodGet, path: "/waffo-pancake/subscription-product-options", permission: authz.PaymentGatewayRead, handler: controller.ListWaffoPancakeSubscriptionProductOptions},
}

// customOAuthPermissionRoutes manage custom OAuth providers, a part of the
// sign-in settings.
var customOAuthPermissionRoutes = []permissionRoute{
	{method: http.MethodPost, path: "/discovery", permission: authz.OptionWrite, handler: controller.FetchCustomOAuthDiscovery},
	{method: http.MethodGet, path: "/", permission: authz.OptionRead, handler: controller.GetCustomOAuthProviders},
	{method: http.MethodGet, path: "/:id", permission: authz.OptionRead, handler: controller.GetCustomOAuthProvider},
	{method: http.MethodPost, path: "/", permission: authz.OptionWrite, handler: controller.CreateCustomOAuthProvider},
	{method: http.MethodPut, path: "/:id", permission: authz.OptionWrite, handler: controller.UpdateCustomOAuthProvider},
	{method: http.MethodDelete, path: "/:id", postPath: "/:id/delete", permission: authz.OptionWrite, handler: controller.DeleteCustomOAuthProvider},
}

var performancePermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/stats", permission: authz.OpsRead, handler: controller.GetPerformanceStats},
	{method: http.MethodDelete, path: "/disk_cache", postPath: "/disk_cache/clear", permission: authz.OpsWrite, handler: controller.ClearDiskCache},
	{method: http.MethodPost, path: "/reset_stats", permission: authz.OpsWrite, handler: controller.ResetPerformanceStats},
	{method: http.MethodPost, path: "/gc", permission: authz.OpsWrite, handler: controller.ForceGC},
	{method: http.MethodGet, path: "/logs", permission: authz.OpsRead, handler: controller.GetLogFiles},
	{method: http.MethodDelete, path: "/logs", postPath: "/logs/clear", permission: authz.OpsWrite, handler: controller.CleanupLogFiles},
}

var taskPluginPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "", permission: authz.PluginRead, handler: controller.ListTaskPlugins},
	{method: http.MethodPost, path: "", permission: authz.PluginWrite, handler: controller.UploadTaskPlugin},
	{method: http.MethodPut, path: "", permission: authz.PluginWrite, handler: controller.UploadTaskPlugin},
	{method: http.MethodGet, path: "/runtime/status", permission: authz.PluginRead, handler: controller.GetTaskPluginRuntime},
	{method: http.MethodGet, path: "/marketplace/sources", permission: authz.PluginRead, handler: controller.GetTaskPluginMarketplaceSources},
	{method: http.MethodPut, path: "/marketplace/sources", permission: authz.PluginWrite, handler: controller.UpdateTaskPluginMarketplaceSources},
	{method: http.MethodGet, path: "/:key", permission: authz.PluginRead, handler: controller.GetTaskPlugin},
	{method: http.MethodGet, path: "/:key/icon", permission: authz.PluginRead, handler: controller.GetTaskPluginIcon},
	{method: http.MethodGet, path: "/:key/versions", permission: authz.PluginRead, handler: controller.GetTaskPluginVersions},
	{method: http.MethodPost, path: "/:key/activate", permission: authz.PluginWrite, handler: controller.ActivateTaskPlugin},
	{method: http.MethodPost, path: "/:key/status", permission: authz.PluginWrite, handler: controller.SetTaskPluginStatus},
	{method: http.MethodPost, path: "/:key/dryrun", permission: authz.PluginWrite, handler: controller.DryRunTaskPlugin},
	{method: http.MethodDelete, path: "/:key/versions/:version", postPath: "/:key/versions/:version/delete", permission: authz.PluginWrite, handler: controller.DeleteTaskPluginVersion},
}

var systemTaskPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/list", permission: authz.OpsRead, handler: controller.ListSystemTasks},
	{method: http.MethodDelete, path: "/history", postPath: "/history/clear", permission: authz.OpsWrite, handler: controller.DeleteSystemTaskHistory},
	{method: http.MethodGet, path: "/current", permission: authz.OpsRead, handler: controller.GetCurrentSystemTask},
	{method: http.MethodGet, path: "/:task_id", permission: authz.OpsRead, handler: controller.GetSystemTask},
}

var systemInfoPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/instances", permission: authz.OpsRead, handler: controller.ListSystemInstances},
	{method: http.MethodGet, path: "/sync", permission: authz.OpsRead, handler: controller.GetNodeSync},
	{method: http.MethodDelete, path: "/stale-instances", postPath: "/stale-instances/clear", permission: authz.OpsWrite, handler: controller.DeleteStaleSystemInstances},
	{method: http.MethodDelete, path: "/instances/:node_name", postPath: "/instances/:node_name/delete", permission: authz.OpsWrite, handler: controller.DeleteStaleSystemInstance},
}

// fingerprintAdminPermissionRoutes are the model audit console routes an
// access token with model_audit:read (GET) or model_audit:write (the rest)
// may call.
var fingerprintAdminPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/references", permission: authz.ModelAuditRead, handler: controller.ListFingerprintReferences},
	{method: http.MethodPost, path: "/references", permission: authz.ModelAuditWrite, handler: controller.CreateFingerprintReference},
	{method: http.MethodPut, path: "/references/:id", permission: authz.ModelAuditWrite, handler: controller.UpdateFingerprintReference},
	{method: http.MethodDelete, path: "/references/:id", postPath: "/references/:id/delete", permission: authz.ModelAuditWrite, handler: controller.DeleteFingerprintReference},
	{method: http.MethodPost, path: "/references/:id/plan", permission: authz.ModelAuditWrite, handler: controller.PlanFingerprintRegistration},
	{method: http.MethodPost, path: "/references/:id/register", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintRegistration},
	{method: http.MethodGet, path: "/runs", permission: authz.ModelAuditRead, handler: controller.ListFingerprintRuns},
	{method: http.MethodGet, path: "/runs/:id", permission: authz.ModelAuditRead, handler: controller.GetFingerprintRun},
	{method: http.MethodPost, path: "/runs/:id/resume", permission: authz.ModelAuditWrite, handler: controller.ResumeFingerprintRegistration},
	{method: http.MethodGet, path: "/baselines", permission: authz.ModelAuditRead, handler: controller.ListFingerprintBaselines},
	{method: http.MethodGet, path: "/baselines/:id", permission: authz.ModelAuditRead, handler: controller.GetFingerprintBaseline},
	{method: http.MethodGet, path: "/batches", permission: authz.ModelAuditRead, handler: controller.ListFingerprintBatches},
	{method: http.MethodGet, path: "/methods", permission: authz.ModelAuditRead, handler: controller.ListFingerprintMethods},
	{method: http.MethodPost, path: "/methods/activate", permission: authz.ModelAuditWrite, handler: controller.ActivateFingerprintMethod},
	{method: http.MethodGet, path: "/evals", permission: authz.ModelAuditRead, handler: controller.ListFingerprintEvals},
	{method: http.MethodGet, path: "/log/status", permission: authz.ModelAuditRead, handler: controller.GetFingerprintLogStatus},
	{method: http.MethodPost, path: "/log/checkpoint", permission: authz.ModelAuditWrite, handler: controller.QueueFingerprintLogCheckpoint},
	{method: http.MethodPost, path: "/log/anchor", permission: authz.ModelAuditWrite, handler: controller.QueueFingerprintLogAnchor},
	{method: http.MethodPost, path: "/log/annotations", permission: authz.ModelAuditWrite, handler: controller.AddFingerprintLogAnnotation},
	{method: http.MethodPost, path: "/batches/lifecycle", permission: authz.ModelAuditWrite, handler: controller.QueueFingerprintBatchLifecycle},
	{method: http.MethodPost, path: "/batches/:batch_id/discard", permission: authz.ModelAuditWrite, handler: controller.DiscardFingerprintBatch},
	{method: http.MethodGet, path: "/evals/bundle", permission: authz.ModelAuditRead, handler: controller.GetFingerprintEvalBundle},
	{method: http.MethodGet, path: "/passive/summary", permission: authz.ModelAuditRead, handler: controller.GetFingerprintPassiveSummary},
	{method: http.MethodGet, path: "/passive/alarms", permission: authz.ModelAuditRead, handler: controller.ListFingerprintPassiveAlarms},
	{method: http.MethodGet, path: "/passive/runtime", permission: authz.ModelAuditRead, handler: controller.GetFingerprintPassiveRuntime},
	{method: http.MethodGet, path: "/references/:id/framing", permission: authz.ModelAuditRead, handler: controller.GetFingerprintFraming},
	{method: http.MethodPost, path: "/references/:id/framing/plan", permission: authz.ModelAuditWrite, handler: controller.PlanFingerprintFraming},
	{method: http.MethodPost, path: "/references/:id/framing", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintFraming},
	{method: http.MethodGet, path: "/e2e", permission: authz.ModelAuditRead, handler: controller.GetFingerprintE2EStatus},
	{method: http.MethodGet, path: "/audit-accounts", permission: authz.ModelAuditRead, handler: controller.ListFingerprintAuditAccounts},
	{method: http.MethodPost, path: "/audit-accounts", permission: authz.ModelAuditWrite, handler: controller.CreateFingerprintAuditAccount},
	{method: http.MethodPost, path: "/audit-accounts/:id/rotate", permission: authz.ModelAuditWrite, handler: controller.RotateFingerprintAuditAccount},
	{method: http.MethodPost, path: "/audit-accounts/:id/retire", permission: authz.ModelAuditWrite, handler: controller.RetireFingerprintAuditAccount},
	{method: http.MethodPost, path: "/audit-accounts/:id/check", permission: authz.ModelAuditWrite, handler: controller.CheckFingerprintAuditAccount},
	{method: http.MethodGet, path: "/audit-targets", permission: authz.ModelAuditRead, handler: controller.ListFingerprintAuditTargets},
	{method: http.MethodPost, path: "/audit-targets", permission: authz.ModelAuditWrite, handler: controller.CreateFingerprintAuditTarget},
	{method: http.MethodPut, path: "/audit-targets/:id", permission: authz.ModelAuditWrite, handler: controller.UpdateFingerprintAuditTarget},
	{method: http.MethodDelete, path: "/audit-targets/:id", postPath: "/audit-targets/:id/delete", permission: authz.ModelAuditWrite, handler: controller.DeleteFingerprintAuditTarget},
	{method: http.MethodPost, path: "/audit-targets/:id/audit", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintAudit},
	{method: http.MethodPost, path: "/audit-targets/:id/confirm", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintConfirm},
	{method: http.MethodPost, path: "/audit-targets/:id/channel-diagnosis", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintChannelDiagnosis},
	{method: http.MethodGet, path: "/audit-targets/:id/channels", permission: authz.ModelAuditRead, handler: controller.ListFingerprintChannelDiagnosis},
	{method: http.MethodGet, path: "/target-suggestions", permission: authz.ModelAuditRead, handler: controller.GetFingerprintTargetSuggestion},
	{method: http.MethodPost, path: "/runs/:id/cancel", permission: authz.ModelAuditWrite, handler: controller.CancelFingerprintRun},
	{method: http.MethodGet, path: "/runs/:id/requests", permission: authz.ModelAuditRead, handler: controller.ListFingerprintRunRequests},
	{method: http.MethodGet, path: "/model-status", permission: authz.ModelAuditRead, handler: controller.ListFingerprintModelStatus},
	{method: http.MethodGet, path: "/incidents", permission: authz.ModelAuditRead, handler: controller.ListFingerprintIncidents},
	{method: http.MethodGet, path: "/incidents/:id", permission: authz.ModelAuditRead, handler: controller.GetFingerprintIncident},
	{method: http.MethodPost, path: "/incidents/:id/actions", permission: authz.ModelAuditWrite, handler: controller.AddFingerprintIncidentAction},
	{method: http.MethodPost, path: "/incidents/:id/resolve", permission: authz.ModelAuditWrite, handler: controller.ResolveFingerprintIncident},
	{method: http.MethodGet, path: "/budget", permission: authz.ModelAuditRead, handler: controller.GetFingerprintBudget},
	{method: http.MethodPost, path: "/baselines/:id/drift", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintDriftCheck},
	{method: http.MethodPost, path: "/baselines/:id/derive-fc-empty-invalid", permission: authz.ModelAuditWrite, handler: controller.DeriveFingerprintBaselineFC},
	{method: http.MethodPost, path: "/references/:id/lineup-pool/plan", permission: authz.ModelAuditWrite, handler: controller.PlanFingerprintLineupPool},
	{method: http.MethodPost, path: "/references/:id/lineup-pool", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintLineupPool},
	{method: http.MethodPost, path: "/references/:id/filler-pool/plan", permission: authz.ModelAuditWrite, handler: controller.PlanFingerprintFillerPool},
	{method: http.MethodPost, path: "/references/:id/filler-pool", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintFillerPool},
	{method: http.MethodGet, path: "/fillers", permission: authz.ModelAuditRead, handler: controller.ListFingerprintFillers},
	{method: http.MethodPost, path: "/fillers/:corpus_id/retire", permission: authz.ModelAuditWrite, handler: controller.RetireFingerprintFiller},
	{method: http.MethodGet, path: "/status", permission: authz.ModelAuditRead, handler: controller.GetFingerprintAdminStatus},
	{method: http.MethodGet, path: "/vendor-keys", permission: authz.ModelAuditRead, handler: controller.ListFingerprintVendorKeys},
	{method: http.MethodPut, path: "/vendor-keys/:source", permission: authz.ModelAuditWrite, handler: controller.SetFingerprintVendorKey},
	{method: http.MethodDelete, path: "/vendor-keys/:source", postPath: "/vendor-keys/:source/delete", permission: authz.ModelAuditWrite, handler: controller.DeleteFingerprintVendorKey},
	{method: http.MethodPost, path: "/vendor-keys/:source/check", permission: authz.ModelAuditWrite, handler: controller.CheckFingerprintVendorKey},
	{method: http.MethodGet, path: "/site-models", permission: authz.ModelAuditRead, handler: controller.ListFingerprintSiteModels},
	{method: http.MethodPost, path: "/audit-targets/bulk", permission: authz.ModelAuditWrite, handler: controller.BulkAddFingerprintAuditTargets},
	{method: http.MethodPost, path: "/audit-targets/bulk-update", permission: authz.ModelAuditWrite, handler: controller.BulkUpdateFingerprintAuditTargets},
	{method: http.MethodPost, path: "/audit-targets/enable-ready", permission: authz.ModelAuditWrite, handler: controller.EnableReadyFingerprintAuditTargets},
	{method: http.MethodGet, path: "/catalog/models", permission: authz.ModelAuditRead, handler: controller.SearchFingerprintCatalog},
	{method: http.MethodPost, path: "/quick-setup/propose", permission: authz.ModelAuditWrite, handler: controller.ProposeFingerprintQuickSetup},
	{method: http.MethodPost, path: "/quick-setup/apply", permission: authz.ModelAuditWrite, handler: controller.ApplyFingerprintQuickSetup},
	{method: http.MethodPost, path: "/quick-setup/register", permission: authz.ModelAuditWrite, handler: controller.RegisterFingerprintQuickSetup},
	{method: http.MethodGet, path: "/registration-queue", permission: authz.ModelAuditRead, handler: controller.ListFingerprintRegistrationQueue},
	{method: http.MethodDelete, path: "/registration-queue/:id", postPath: "/registration-queue/:id/delete", permission: authz.ModelAuditWrite, handler: controller.DeleteFingerprintRegistrationQueueItem},
	{method: http.MethodGet, path: "/setup", permission: authz.ModelAuditRead, handler: controller.GetFingerprintSetup},
	{method: http.MethodGet, path: "/quick-checks", permission: authz.ModelAuditRead, handler: controller.ListFingerprintQuickChecks},
	{method: http.MethodGet, path: "/quick-checks/latest", permission: authz.ModelAuditRead, handler: controller.ListLatestFingerprintQuickChecks},
	{method: http.MethodGet, path: "/quick-checks/:id", permission: authz.ModelAuditRead, handler: controller.GetFingerprintQuickCheck},
	{method: http.MethodPost, path: "/quick-checks/estimate", permission: authz.ModelAuditWrite, handler: controller.EstimateFingerprintQuickChecks},
	{method: http.MethodPost, path: "/quick-checks", permission: authz.ModelAuditWrite, handler: controller.StartFingerprintQuickChecks},
	{method: http.MethodPost, path: "/quick-checks/:id/cancel", permission: authz.ModelAuditWrite, handler: controller.CancelFingerprintQuickCheck},
}

// fingerprintAdminSessionRoutes refuse every access token (static session
// rules in middleware/access_token_routes.go) and need the same permission
// from the browser session.
var fingerprintAdminSessionRoutes = []permissionRoute{
	{method: http.MethodPost, path: "/log/init", permission: authz.ModelAuditWrite, handler: controller.InitFingerprintLog},
	{method: http.MethodPost, path: "/log/keys", permission: authz.ModelAuditWrite, handler: controller.ChangeFingerprintLogKeys},
	{method: http.MethodPost, path: "/evals/import", permission: authz.ModelAuditWrite, handler: controller.ImportFingerprintEvalBundle},
	{method: http.MethodGet, path: "/batches/:batch_id/review", permission: authz.ModelAuditRead, handler: controller.GetFingerprintBatchReview},
	{method: http.MethodPost, path: "/batches/:batch_id/review", permission: authz.ModelAuditWrite, handler: controller.ReviewFingerprintBatch},
	{method: http.MethodGet, path: "/fillers/:corpus_id/review", permission: authz.ModelAuditRead, handler: controller.GetFingerprintFillerReview},
	{method: http.MethodPost, path: "/fillers/:corpus_id/review", permission: authz.ModelAuditWrite, handler: controller.ReviewFingerprintFiller},
}
