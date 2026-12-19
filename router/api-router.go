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
		apiRouter.GET("/rankings", middleware.HeaderNavModuleAuth("rankings"), controller.GetRankings)
		apiRouter.GET("/captcha", middleware.CaptchaRateLimit(), middleware.DisableCache(), controller.GetRegisterCaptcha)
		apiRouter.GET("/verification", middleware.RegisterCodeRateLimit(), middleware.EmailVerificationRateLimit(), middleware.TurnstileCheck(), middleware.RegisterCaptchaCheck(false), controller.SendEmailVerification)
		apiRouter.GET("/reset_password", middleware.CriticalRateLimit(), middleware.TurnstileCheck(), controller.SendPasswordResetEmail)
		apiRouter.POST("/user/reset", middleware.CriticalRateLimit(), anonymousRequestBodyLimit, controller.ResetPassword)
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

		userRoute := apiRouter.Group("/user")
		{
			userRoute.POST("/auth/refresh", middleware.SessionCookieOriginGuard(), middleware.AuthRefreshRateLimit(), middleware.DisableCache(), controller.RefreshAuth)
			userRoute.POST("/auth/logout", middleware.SessionCookieOriginGuard(), middleware.CriticalRateLimit(), middleware.DisableCache(), controller.AuthLogout)
			userRoute.POST("/register", middleware.RegisterAttemptRateLimit(), middleware.CriticalRateLimit(), anonymousRequestBodyLimit, middleware.TurnstileCheck(), middleware.RegisterCaptchaCheck(true), controller.Register)
			userRoute.GET("/login/encryption-key", middleware.DisableCache(), controller.GetPasswordEncryptionKey)
			userRoute.POST("/login", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, middleware.TurnstileCheck(), controller.Login)
			userRoute.POST("/login/2fa", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.Verify2FALogin)
			userRoute.POST("/login/verify", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.VerifyLogin)
			userRoute.POST("/login/passkey/begin", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.LoginPasskeyBegin)
			userRoute.POST("/login/passkey/finish", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.LoginPasskeyFinish)
			userRoute.POST("/passkey/login/begin", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PasskeyLoginBegin)
			userRoute.POST("/passkey/login/finish", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PasskeyLoginFinish)
			//userRoute.POST("/tokenlog", middleware.CriticalRateLimit(), controller.TokenLog)
			userRoute.POST("/epay/notify", anonymousRequestBodyLimit, controller.EpayNotify)
			userRoute.GET("/epay/notify", controller.EpayNotify)
			userRoute.GET("/groups", controller.GetUserGroups)

			selfRoute := userRoute.Group("/")
			selfRoute.Use(middleware.DisableCache(), middleware.UserAuth())
			{
				selfRoute.GET("/sessions", middleware.DisableCache(), controller.GetLoginSessions)
				selfRoute.DELETE("/sessions/:sid", middleware.DisableCache(), controller.DeleteLoginSession)
				selfRoute.POST("/sessions/revoke-others", middleware.DisableCache(), controller.RevokeOtherLoginSessions)
				selfRoute.GET("/self/groups", controller.GetUserGroups)
				selfRoute.GET("/self", controller.GetSelf)
				selfRoute.GET("/models", controller.GetUserModels)
				selfRoute.PUT("/self", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.UpdateSelf)
				selfRoute.DELETE("/self", middleware.DisableCache(), controller.DeleteSelf)
				accessTokenRoute := selfRoute.Group("/access_tokens")
				accessTokenRoute.Use(middleware.DisableCache())
				{
					accessTokenRoute.GET("", controller.ListAccessTokens)
					accessTokenRoute.GET("/catalog", controller.GetAccessTokenCatalog)
					accessTokenRoute.GET("/scopes", controller.GetAccessTokenScopes)
					accessTokenRoute.POST("", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.CreateAccessToken)
					accessTokenRoute.PATCH("/:id", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.UpdateAccessToken)
					accessTokenRoute.DELETE("/:id", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.DeleteAccessToken)
					accessTokenRoute.DELETE("/legacy", middleware.CriticalRateLimit(), middleware.UserCriticalRateLimit("access-token"), controller.RevokeLegacyAccessToken)
				}
				selfRoute.GET("/passkey", controller.PasskeyStatus)
				selfRoute.POST("/passkey/register/begin", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyRegisterBegin)
				selfRoute.POST("/passkey/register/finish", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyRegisterFinish)
				selfRoute.POST("/passkey/verify/begin", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyVerifyBegin)
				selfRoute.POST("/passkey/verify/finish", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyVerifyFinish)
				selfRoute.DELETE("/passkey", middleware.DisableCache(), controller.PasskeyDelete)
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

				// Custom OAuth bindings
				selfRoute.GET("/oauth/bindings", controller.GetUserOAuthBindings)
				selfRoute.DELETE("/oauth/bindings/:provider_id", controller.UnbindCustomOAuth)
			}

			adminRoute := userRoute.Group("/")
			adminRoute.Use(middleware.AdminAuth())
			{
				adminRoute.GET("/", controller.GetAllUsers)
				handlePermissionRoute(adminRoute, http.MethodGet, "/topup", authz.BillingRead, controller.GetAllTopUps)
				handlePermissionRoute(adminRoute, http.MethodPost, "/topup/complete", authz.BillingWrite, controller.AdminCompleteTopUp)
				adminRoute.GET("/search", controller.SearchUsers)
				adminRoute.GET("/:id/oauth/bindings", controller.GetUserOAuthBindingsByAdmin)
				adminRoute.DELETE("/:id/oauth/bindings/:provider_id", controller.UnbindCustomOAuthByAdmin)
				adminRoute.DELETE("/:id/bindings/:binding_type", controller.AdminClearUserBinding)
				adminRoute.GET("/:id", controller.GetUser)
				adminRoute.POST("/", controller.CreateUser)
				adminRoute.POST("/manage", controller.ManageUser)
				adminRoute.PUT("/", controller.UpdateUser)
				adminRoute.DELETE("/:id", controller.DeleteUser)
				adminRoute.DELETE("/:id/reset_passkey", controller.AdminResetPasskey)

				// Admin 2FA routes
				adminRoute.GET("/2fa/stats", controller.Admin2FAStats)
				adminRoute.DELETE("/:id/2fa", controller.AdminDisable2FA)

				// Invite abuse rule preview: it reveals who recharged.
				handlePermissionRoute(adminRoute, http.MethodGet, "/invite_abuse/preview", authz.BillingRead, controller.GetInviteAbusePreview)
			}
		}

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
		for _, route := range subscriptionAdminPermissionRoutes {
			handlePermissionRoute(subscriptionAdminRoute, route.method, route.path, route.permission, route.handler)
		}

		// Subscription payment callbacks (no auth)
		apiRouter.POST("/subscription/epay/notify", anonymousRequestBodyLimit, controller.SubscriptionEpayNotify)
		apiRouter.GET("/subscription/epay/notify", controller.SubscriptionEpayNotify)
		apiRouter.GET("/subscription/epay/return", controller.SubscriptionEpayReturn)
		apiRouter.POST("/subscription/epay/return", anonymousRequestBodyLimit, controller.SubscriptionEpayReturn)
		optionRoute := apiRouter.Group("/option")
		optionRoute.Use(middleware.RootAuth())
		{
			optionRoute.GET("/", controller.GetOptions)
			optionRoute.GET("/client_ip", middleware.DisableCache(), controller.GetClientIP)
			optionRoute.GET("/request_policy", controller.GetRequestPolicy)
			optionRoute.PATCH("/request_policy", controller.UpdateRequestPolicy)
			optionRoute.PUT("/", controller.UpdateOption)
			optionRoute.PUT("/passkey/domains", controller.UpdatePasskeyDomains)
			optionRoute.PUT("/invite_abuse", controller.UpdateInviteAbuseOptions)
			optionRoute.PUT("/model_square", controller.UpdateModelSquareOptions)
			optionRoute.POST("/notice/popup", controller.PublishNoticePopup)
			optionRoute.POST("/notice/image", controller.UploadNoticeImage)
			optionRoute.GET("/model_pricing", controller.GetModelPricingConfig)
			optionRoute.GET("/model_pricing/issues", controller.GetModelPricingIssues)
			optionRoute.PATCH("/model_pricing", controller.UpdateModelPricingConfig)
			optionRoute.POST("/model_pricing/convert", controller.PreviewModelPricingConversion)
			optionRoute.POST("/model_pricing/convert_all", controller.ConvertAllModelPricing)
			optionRoute.POST("/model_pricing/preview", controller.PreviewModelPricing)
			optionRoute.POST("/payment_compliance", controller.ConfirmPaymentCompliance)
			optionRoute.GET("/channel_affinity_cache", controller.GetChannelAffinityCacheStats)
			optionRoute.DELETE("/channel_affinity_cache", controller.ClearChannelAffinityCache)
			optionRoute.POST("/rest_model_ratio", controller.ResetModelRatio)
			optionRoute.GET("/waffo-pancake/catalog", controller.ListWaffoPancakeCatalog)
			optionRoute.POST("/waffo-pancake/pair", controller.CreateWaffoPancakePair)
			optionRoute.POST("/waffo-pancake/save", controller.SaveWaffoPancake)
			optionRoute.POST("/waffo-pancake/subscription-product", controller.CreateWaffoPancakeSubscriptionProduct)
			optionRoute.GET("/waffo-pancake/subscription-product-options", controller.ListWaffoPancakeSubscriptionProductOptions)
		}

		// Custom OAuth provider management (root only)
		customOAuthRoute := apiRouter.Group("/custom-oauth-provider")
		customOAuthRoute.Use(middleware.RootAuth())
		{
			customOAuthRoute.POST("/discovery", controller.FetchCustomOAuthDiscovery)
			customOAuthRoute.GET("/", controller.GetCustomOAuthProviders)
			customOAuthRoute.GET("/:id", controller.GetCustomOAuthProvider)
			customOAuthRoute.POST("/", controller.CreateCustomOAuthProvider)
			customOAuthRoute.PUT("/:id", controller.UpdateCustomOAuthProvider)
			customOAuthRoute.DELETE("/:id", controller.DeleteCustomOAuthProvider)
		}
		performanceRoute := apiRouter.Group("/performance")
		performanceRoute.Use(middleware.RootAuth())
		{
			performanceRoute.GET("/stats", controller.GetPerformanceStats)
			performanceRoute.DELETE("/disk_cache", controller.ClearDiskCache)
			performanceRoute.POST("/reset_stats", controller.ResetPerformanceStats)
			performanceRoute.POST("/gc", controller.ForceGC)
			performanceRoute.GET("/logs", controller.GetLogFiles)
			performanceRoute.DELETE("/logs", controller.CleanupLogFiles)
		}
		ratioSyncRoute := apiRouter.Group("/ratio_sync")
		ratioSyncRoute.Use(middleware.RootAuth())
		{
			ratioSyncRoute.GET("/channels", controller.GetSyncableChannels)
			ratioSyncRoute.POST("/fetch", controller.FetchUpstreamRatios)
		}
		taskPluginRoute := apiRouter.Group("/plugin/task")
		taskPluginRoute.Use(middleware.RootAuth())
		{
			taskPluginRoute.GET("", controller.ListTaskPlugins)
			taskPluginRoute.POST("", controller.UploadTaskPlugin)
			taskPluginRoute.PUT("", controller.UploadTaskPlugin)
			taskPluginRoute.GET("/runtime/status", controller.GetTaskPluginRuntime)
			taskPluginRoute.GET("/marketplace/sources", controller.GetTaskPluginMarketplaceSources)
			taskPluginRoute.PUT("/marketplace/sources", controller.UpdateTaskPluginMarketplaceSources)
			taskPluginRoute.GET("/:key", controller.GetTaskPlugin)
			taskPluginRoute.GET("/:key/icon", controller.GetTaskPluginIcon)
			taskPluginRoute.GET("/:key/versions", controller.GetTaskPluginVersions)
			taskPluginRoute.POST("/:key/activate", controller.ActivateTaskPlugin)
			taskPluginRoute.POST("/:key/status", controller.SetTaskPluginStatus)
			taskPluginRoute.POST("/:key/dryrun", controller.DryRunTaskPlugin)
			taskPluginRoute.DELETE("/:key/versions/:version", controller.DeleteTaskPluginVersion)
		}
		handlePermissionRoute(apiRouter.Group("", middleware.AdminAuth()), http.MethodGet, "/task_plugin_options", authz.TaskPluginBind, controller.GetTaskPluginOptions)
		// Channel editors read the instances to bind them; changing them is
		// plugin management, as installing a plugin is.
		handlePermissionRoute(apiRouter.Group("", middleware.AdminAuth()), http.MethodGet, "/request_plugin/instances", authz.TaskPluginBind, controller.GetRequestPluginInstances)
		requestPluginRoute := apiRouter.Group("/request_plugin")
		requestPluginRoute.Use(middleware.RootAuth())
		{
			requestPluginRoute.PUT("/instances", controller.UpdateRequestPluginInstances)
			requestPluginRoute.POST("/dry_run", controller.DryRunRequestPlugins)
		}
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
			tokenRoute.DELETE("/:id", controller.DeleteToken)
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
		for _, route := range redemptionPermissionRoutes {
			handlePermissionRoute(redemptionRoute, route.method, route.path, route.permission, route.handler)
		}
		handlePermissionRoute(apiRouter.Group("", middleware.DisableCache(), middleware.AdminAuth()), http.MethodGet, "/audit", authz.AuditRead, controller.GetAuditLogs)
		apiRouter.GET("/audit/self", middleware.DisableCache(), middleware.UserAuth(), controller.GetAuditLogs)
		logRoute := apiRouter.Group("/log")
		logRoute.GET("/", middleware.AdminAuth(), controller.GetAllLogs)
		logRoute.GET("/stat", middleware.AdminAuth(), controller.GetLogsStat)
		logRoute.GET("/self/stat", middleware.UserAuth(), controller.GetLogsSelfStat)
		logRoute.GET("/channel_affinity_usage_cache", middleware.AdminAuth(), controller.GetChannelAffinityUsageCacheStats)
		logRoute.GET("/search", middleware.AdminAuth(), controller.SearchAllLogs)
		logRoute.GET("/self", middleware.UserAuth(), controller.GetUserLogs)
		logRoute.GET("/export", middleware.AdminAuth(), controller.ExportAllLogs)
		logRoute.GET("/self/export", middleware.UserAuth(), controller.ExportUserLogs)
		logRoute.GET("/self/search", middleware.UserAuth(), middleware.SearchRateLimit(), controller.SearchUserLogs)

		systemTaskRoute := apiRouter.Group("/system-task")
		systemTaskRoute.Use(middleware.RootAuth())
		{
			systemTaskRoute.POST("/log-cleanup", controller.CreateLogCleanupSystemTask)
			systemTaskRoute.GET("/list", controller.ListSystemTasks)
			systemTaskRoute.DELETE("/history", controller.DeleteSystemTaskHistory)
			systemTaskRoute.GET("/current", controller.GetCurrentSystemTask)
			systemTaskRoute.GET("/:task_id", controller.GetSystemTask)
		}
		systemInfoRoute := apiRouter.Group("/system-info")
		systemInfoRoute.Use(middleware.RootAuth())
		{
			systemInfoRoute.GET("/instances", controller.ListSystemInstances)
			systemInfoRoute.GET("/sync", controller.GetNodeSync)
			systemInfoRoute.DELETE("/stale-instances", controller.DeleteStaleSystemInstances)
			systemInfoRoute.DELETE("/instances/:node_name", controller.DeleteStaleSystemInstance)
		}
		// Model fingerprint audit administration (reference sources, baseline
		// registration and its results).
		fingerprintAdminRoute := apiRouter.Group("/fingerprints/admin")
		fingerprintAdminRoute.Use(middleware.RootAuth(), controller.FingerprintConsoleWrites)
		{
			fingerprintAdminRoute.GET("/references", controller.ListFingerprintReferences)
			fingerprintAdminRoute.POST("/references", controller.CreateFingerprintReference)
			fingerprintAdminRoute.PUT("/references/:id", controller.UpdateFingerprintReference)
			fingerprintAdminRoute.DELETE("/references/:id", controller.DeleteFingerprintReference)
			fingerprintAdminRoute.POST("/references/:id/plan", controller.PlanFingerprintRegistration)
			fingerprintAdminRoute.POST("/references/:id/register", controller.StartFingerprintRegistration)
			fingerprintAdminRoute.GET("/runs", controller.ListFingerprintRuns)
			fingerprintAdminRoute.GET("/runs/:id", controller.GetFingerprintRun)
			fingerprintAdminRoute.POST("/runs/:id/resume", controller.ResumeFingerprintRegistration)
			fingerprintAdminRoute.GET("/baselines", controller.ListFingerprintBaselines)
			fingerprintAdminRoute.GET("/baselines/:id", controller.GetFingerprintBaseline)
			fingerprintAdminRoute.GET("/batches", controller.ListFingerprintBatches)
			fingerprintAdminRoute.GET("/methods", controller.ListFingerprintMethods)
			fingerprintAdminRoute.POST("/methods/activate", controller.ActivateFingerprintMethod)
			fingerprintAdminRoute.GET("/evals", controller.ListFingerprintEvals)

			// Transparency log administration (controller/fingerprint_log.go).
			fingerprintAdminRoute.GET("/log/status", controller.GetFingerprintLogStatus)
			fingerprintAdminRoute.POST("/log/init", controller.InitFingerprintLog)
			fingerprintAdminRoute.POST("/log/checkpoint", controller.QueueFingerprintLogCheckpoint)
			fingerprintAdminRoute.POST("/log/anchor", controller.QueueFingerprintLogAnchor)
			fingerprintAdminRoute.POST("/log/keys", controller.ChangeFingerprintLogKeys)
			fingerprintAdminRoute.POST("/log/annotations", controller.AddFingerprintLogAnnotation)
			fingerprintAdminRoute.POST("/batches/lifecycle", controller.QueueFingerprintBatchLifecycle)
			fingerprintAdminRoute.POST("/batches/:batch_id/discard", controller.DiscardFingerprintBatch)
			fingerprintAdminRoute.GET("/evals/bundle", controller.GetFingerprintEvalBundle)
			fingerprintAdminRoute.POST("/evals/import", controller.ImportFingerprintEvalBundle)

			// Passive statistics and token framing.
			fingerprintAdminRoute.GET("/passive/summary", controller.GetFingerprintPassiveSummary)
			fingerprintAdminRoute.GET("/passive/alarms", controller.ListFingerprintPassiveAlarms)
			fingerprintAdminRoute.GET("/passive/runtime", controller.GetFingerprintPassiveRuntime)
			fingerprintAdminRoute.GET("/references/:id/framing", controller.GetFingerprintFraming)
			fingerprintAdminRoute.POST("/references/:id/framing/plan", controller.PlanFingerprintFraming)
			fingerprintAdminRoute.POST("/references/:id/framing", controller.StartFingerprintFraming)

			// End-to-end audits and audit accounts.
			fingerprintAdminRoute.GET("/e2e", controller.GetFingerprintE2EStatus)
			fingerprintAdminRoute.GET("/audit-accounts", controller.ListFingerprintAuditAccounts)
			fingerprintAdminRoute.POST("/audit-accounts", controller.CreateFingerprintAuditAccount)
			fingerprintAdminRoute.POST("/audit-accounts/:id/rotate", controller.RotateFingerprintAuditAccount)
			fingerprintAdminRoute.POST("/audit-accounts/:id/retire", controller.RetireFingerprintAuditAccount)
			fingerprintAdminRoute.POST("/audit-accounts/:id/check", controller.CheckFingerprintAuditAccount)

			// Audit runner.
			fingerprintAdminRoute.GET("/audit-targets", controller.ListFingerprintAuditTargets)
			fingerprintAdminRoute.POST("/audit-targets", controller.CreateFingerprintAuditTarget)
			fingerprintAdminRoute.PUT("/audit-targets/:id", controller.UpdateFingerprintAuditTarget)
			fingerprintAdminRoute.DELETE("/audit-targets/:id", controller.DeleteFingerprintAuditTarget)
			fingerprintAdminRoute.POST("/audit-targets/:id/audit", controller.StartFingerprintAudit)
			fingerprintAdminRoute.POST("/audit-targets/:id/confirm", controller.StartFingerprintConfirm)
			fingerprintAdminRoute.POST("/audit-targets/:id/channel-diagnosis", controller.StartFingerprintChannelDiagnosis)
			fingerprintAdminRoute.GET("/audit-targets/:id/channels", controller.ListFingerprintChannelDiagnosis)
			fingerprintAdminRoute.GET("/target-suggestions", controller.GetFingerprintTargetSuggestion)
			fingerprintAdminRoute.POST("/runs/:id/cancel", controller.CancelFingerprintRun)
			fingerprintAdminRoute.GET("/runs/:id/requests", controller.ListFingerprintRunRequests)
			fingerprintAdminRoute.GET("/model-status", controller.ListFingerprintModelStatus)
			fingerprintAdminRoute.GET("/incidents", controller.ListFingerprintIncidents)
			fingerprintAdminRoute.GET("/incidents/:id", controller.GetFingerprintIncident)
			fingerprintAdminRoute.POST("/incidents/:id/actions", controller.AddFingerprintIncidentAction)
			fingerprintAdminRoute.POST("/incidents/:id/resolve", controller.ResolveFingerprintIncident)
			fingerprintAdminRoute.GET("/budget", controller.GetFingerprintBudget)
			fingerprintAdminRoute.POST("/baselines/:id/drift", controller.StartFingerprintDriftCheck)
			fingerprintAdminRoute.POST("/baselines/:id/derive-fc-empty-invalid", controller.DeriveFingerprintBaselineFC)
			fingerprintAdminRoute.POST("/references/:id/lineup-pool/plan", controller.PlanFingerprintLineupPool)
			fingerprintAdminRoute.POST("/references/:id/lineup-pool", controller.StartFingerprintLineupPool)
			fingerprintAdminRoute.GET("/batches/:batch_id/review", controller.GetFingerprintBatchReview)
			fingerprintAdminRoute.POST("/batches/:batch_id/review", controller.ReviewFingerprintBatch)
			// Filler corpora (controller/fingerprint_filler.go).
			fingerprintAdminRoute.POST("/references/:id/filler-pool/plan", controller.PlanFingerprintFillerPool)
			fingerprintAdminRoute.POST("/references/:id/filler-pool", controller.StartFingerprintFillerPool)
			fingerprintAdminRoute.GET("/fillers", controller.ListFingerprintFillers)
			fingerprintAdminRoute.GET("/fillers/:corpus_id/review", controller.GetFingerprintFillerReview)
			fingerprintAdminRoute.POST("/fillers/:corpus_id/review", controller.ReviewFingerprintFiller)
			fingerprintAdminRoute.POST("/fillers/:corpus_id/retire", controller.RetireFingerprintFiller)

			// System overview.
			fingerprintAdminRoute.GET("/status", controller.GetFingerprintAdminStatus)
			// Simpler setup (controller/fingerprint_easy.go): vendor keys,
			// the site's model names, bulk add, one-click setup and its
			// registration queue, the setup status and the quick checks.
			fingerprintAdminRoute.GET("/vendor-keys", controller.ListFingerprintVendorKeys)
			fingerprintAdminRoute.PUT("/vendor-keys/:source", controller.SetFingerprintVendorKey)
			fingerprintAdminRoute.DELETE("/vendor-keys/:source", controller.DeleteFingerprintVendorKey)
			fingerprintAdminRoute.POST("/vendor-keys/:source/check", controller.CheckFingerprintVendorKey)
			fingerprintAdminRoute.GET("/site-models", controller.ListFingerprintSiteModels)
			fingerprintAdminRoute.POST("/audit-targets/bulk", controller.BulkAddFingerprintAuditTargets)
			fingerprintAdminRoute.POST("/audit-targets/bulk-update", controller.BulkUpdateFingerprintAuditTargets)
			fingerprintAdminRoute.POST("/audit-targets/enable-ready", controller.EnableReadyFingerprintAuditTargets)
			fingerprintAdminRoute.GET("/catalog/models", controller.SearchFingerprintCatalog)
			fingerprintAdminRoute.POST("/quick-setup/propose", controller.ProposeFingerprintQuickSetup)
			fingerprintAdminRoute.POST("/quick-setup/apply", controller.ApplyFingerprintQuickSetup)
			fingerprintAdminRoute.POST("/quick-setup/register", controller.RegisterFingerprintQuickSetup)
			fingerprintAdminRoute.GET("/registration-queue", controller.ListFingerprintRegistrationQueue)
			fingerprintAdminRoute.DELETE("/registration-queue/:id", controller.DeleteFingerprintRegistrationQueueItem)
			fingerprintAdminRoute.GET("/setup", controller.GetFingerprintSetup)
			fingerprintAdminRoute.GET("/quick-checks", controller.ListFingerprintQuickChecks)
			fingerprintAdminRoute.GET("/quick-checks/latest", controller.ListLatestFingerprintQuickChecks)
			fingerprintAdminRoute.GET("/quick-checks/:id", controller.GetFingerprintQuickCheck)
			fingerprintAdminRoute.POST("/quick-checks/estimate", controller.EstimateFingerprintQuickChecks)
			fingerprintAdminRoute.POST("/quick-checks", controller.StartFingerprintQuickChecks)
			fingerprintAdminRoute.POST("/quick-checks/:id/cancel", controller.CancelFingerprintQuickCheck)
		}
		// Read-only transparency log (dt §9.1): anonymous while the log is
		// public, root only (RootAuth, ops:read) otherwise.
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
		// them, root always (FingerprintPublicStatus).
		apiRouter.GET("/fingerprints/models", middleware.DisableCache(), middleware.FingerprintPublicStatus(), controller.ListFingerprintPublicModels)

		dataRoute := apiRouter.Group("/data")
		dataRoute.GET("/perf-metrics/summary", middleware.DisableCache(), middleware.AdminAuth(), controller.GetDashboardPerfMetricsSummary)
		dataRoute.GET("/", middleware.AdminAuth(), controller.GetAllQuotaDates)
		dataRoute.GET("/users", middleware.AdminAuth(), controller.GetQuotaDatesByUser)
		dataRoute.GET("/self", middleware.UserAuth(), controller.GetUserQuotaDates)
		dataRoute.GET("/flow", middleware.AdminAuth(), controller.GetAllFlowQuotaDates)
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
			prefillGroupRoute.DELETE("/:id", controller.DeletePrefillGroup)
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
			vendorRoute.DELETE("/:id", controller.DeleteVendorMeta)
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
			modelsRoute.DELETE("/:id", controller.DeleteModelMeta)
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
			deploymentsRoute.DELETE("/:id", controller.DeleteDeployment)
		}
	}
}

// subscriptionAdminPermissionRoutes manage plans and user subscriptions: plan
// prices, gateway product ids, purchases and free grants are recharge data.
var subscriptionAdminPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/plans", permission: authz.BillingRead, handler: controller.AdminListSubscriptionPlans},
	{method: http.MethodPost, path: "/plans", permission: authz.BillingWrite, handler: controller.AdminCreateSubscriptionPlan},
	{method: http.MethodPut, path: "/plans/:id", permission: authz.BillingWrite, handler: controller.AdminUpdateSubscriptionPlan},
	{method: http.MethodPatch, path: "/plans/:id", permission: authz.BillingWrite, handler: controller.AdminUpdateSubscriptionPlanStatus},
	{method: http.MethodPost, path: "/bind", permission: authz.BillingWrite, handler: controller.AdminBindSubscription},
	{method: http.MethodPost, path: "/plans/:id/subscriptions/reset", permission: authz.BillingWrite, handler: controller.AdminResetPlanSubscriptions},
	{method: http.MethodGet, path: "/users/:id/subscriptions", permission: authz.BillingRead, handler: controller.AdminListUserSubscriptions},
	{method: http.MethodPost, path: "/users/:id/subscriptions", permission: authz.BillingWrite, handler: controller.AdminCreateUserSubscription},
	{method: http.MethodPost, path: "/users/:id/subscriptions/reset", permission: authz.BillingWrite, handler: controller.AdminResetUserSubscriptionsByPlan},
	{method: http.MethodPost, path: "/user_subscriptions/:id/invalidate", permission: authz.BillingWrite, handler: controller.AdminInvalidateUserSubscription},
	{method: http.MethodDelete, path: "/user_subscriptions/:id", permission: authz.BillingWrite, handler: controller.AdminDeleteUserSubscription},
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
	{method: http.MethodDelete, path: "/invalid", permission: authz.RedemptionWrite, handler: controller.DeleteInvalidRedemption},
	{method: http.MethodDelete, path: "/:id", permission: authz.RedemptionWrite, handler: controller.DeleteRedemption},
}
