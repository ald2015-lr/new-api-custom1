package router

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/relay"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
)

func SetRelayRouter(router *gin.Engine) {
	router.Use(middleware.TrackRequest())
	router.Use(middleware.CORS())
	router.Use(middleware.DecompressRequestMiddleware())
	router.Use(middleware.BodyStorageCleanup()) // 清理请求体存储
	router.Use(middleware.StatsMiddleware())
	// https://platform.openai.com/docs/api-reference/introduction
	modelsRouter := router.Group("/v1/models")
	modelsRouter.Use(middleware.RouteTag("relay"))
	// Reads answered per API key carry the private-response headers, the
	// refusals of TokenAuth included.
	modelsRouter.Use(middleware.NoSharedCache())
	modelsRouter.Use(middleware.TokenAuth())
	{
		modelsRouter.GET("", func(c *gin.Context) {
			switch {
			case c.GetHeader("x-api-key") != "" && c.GetHeader("anthropic-version") != "":
				controller.ListModels(c, constant.ChannelTypeAnthropic)
			case c.GetHeader("x-goog-api-key") != "" || c.Query("key") != "" || common.GetContextKeyBool(c, constant.ContextKeyGeminiQueryKey): // 单独的适配
				controller.ListModels(c, constant.ChannelTypeGemini)
			default:
				controller.ListModels(c, constant.ChannelTypeOpenAI)
			}
		})

		modelsRouter.GET("/:model", func(c *gin.Context) {
			switch {
			case c.GetHeader("x-api-key") != "" && c.GetHeader("anthropic-version") != "":
				controller.RetrieveModel(c, constant.ChannelTypeAnthropic)
			default:
				controller.RetrieveModel(c, constant.ChannelTypeOpenAI)
			}
		})
	}

	// NovelAI account endpoints, answered by new-api for the calling token
	// (see controller.GetNovelAISubscription); /v1 serves clients whose
	// NovelAI base URL ends in /v1.
	for _, prefix := range []string{"", "/v1"} {
		novelAIUserRouter := router.Group(prefix)
		novelAIUserRouter.Use(middleware.RouteTag("relay"))
		novelAIUserRouter.Use(middleware.NoSharedCache())
		novelAIUserRouter.Use(middleware.TokenAuth())
		novelAIUserRouter.GET(relayconstant.NovelAIUserSubscriptionPath, controller.GetNovelAISubscription)
		novelAIUserRouter.GET(relayconstant.NovelAIUserDataPath, controller.GetNovelAIUserData)
	}

	geminiRouter := router.Group("/v1beta/models")
	geminiRouter.Use(middleware.RouteTag("relay"))
	geminiRouter.Use(middleware.NoSharedCache())
	geminiRouter.Use(middleware.TokenAuth())
	{
		geminiRouter.GET("", func(c *gin.Context) {
			controller.ListModels(c, constant.ChannelTypeGemini)
		})
	}

	geminiCompatibleRouter := router.Group("/v1beta/openai/models")
	geminiCompatibleRouter.Use(middleware.RouteTag("relay"))
	geminiCompatibleRouter.Use(middleware.NoSharedCache())
	geminiCompatibleRouter.Use(middleware.TokenAuth())
	{
		geminiCompatibleRouter.GET("", func(c *gin.Context) {
			controller.ListModels(c, constant.ChannelTypeOpenAI)
		})
	}

	playgroundRouter := router.Group("/pg")
	playgroundRouter.Use(middleware.RouteTag("relay"))
	playgroundRouter.Use(middleware.SystemPerformanceCheck())
	playgroundRouter.Use(middleware.UserAuth(), middleware.CountApiCall(), middleware.Distribute())
	{
		playgroundRouter.POST("/chat/completions", controller.Playground)
	}
	relayV1Router := router.Group("/v1")
	relayV1Router.Use(middleware.RouteTag("relay"))
	relayV1Router.Use(middleware.SystemPerformanceCheck())
	relayV1Router.Use(middleware.TokenAuth())
	{
		// Responses WebSocket route. Channel selection happens after the first
		// response.create event; each event runs the ordinary request limiter.
		relayV1Router.GET("/responses", controller.ResponsesWebSocket)
	}
	relayV1Router.Use(middleware.TokenRateLimit(), middleware.ModelRequestRateLimit())
	{
		// WebSocket 路由（统一到 Relay）
		wsRouter := relayV1Router.Group("")
		wsRouter.Use(middleware.Distribute(), middleware.PerModelRequestRateLimit())
		wsRouter.GET("/realtime", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAIRealtime)
		})
	}
	{
		//http router
		httpRouter := relayV1Router.Group("")
		httpRouter.Use(middleware.Distribute(), middleware.PerModelRequestRateLimit())

		// claude related routes
		// TODO: /messages/count_tokens is disabled. The current controller.CountClaudeTokens
		// httpRouter.POST("/messages/count_tokens", controller.CountClaudeTokens)
		httpRouter.POST("/messages", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatClaude)
		})

		// chat related routes
		httpRouter.POST("/completions", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAI)
		})
		httpRouter.POST("/chat/completions", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAI)
		})

		// response related routes
		httpRouter.POST("/responses/compact", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAIResponsesCompaction)
		})

		// alpha search related routes (Codex standalone web search)
		httpRouter.POST("/alpha/search", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAIAlphaSearch)
		})

		// DeepSeek Search and Fetch API routes
		httpRouter.POST("/tools/search", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatDeepSeekTools)
		})
		httpRouter.POST("/tools/fetch", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatDeepSeekTools)
		})

		// image related routes. /images/generations and /images/edits are
		// host protocol endpoints (openai_image) registered by
		// SetTaskPluginProtocolRouter; unclaimed models fall back to Relay.
		httpRouter.POST("/edits", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAIImage)
		})

		// NovelAI native image routes, for clients whose NovelAI base URL ends in /v1
		registerNovelAIImageRoutes(httpRouter)

		// embedding related routes
		httpRouter.POST("/embeddings", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatEmbedding)
		})

		// audio related routes
		httpRouter.POST("/audio/transcriptions", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAIAudio)
		})
		httpRouter.POST("/audio/translations", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAIAudio)
		})
		httpRouter.POST("/audio/speech", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAIAudio)
		})

		// rerank related routes
		httpRouter.POST("/rerank", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatRerank)
		})

		// gemini relay routes
		httpRouter.POST("/engines/:model/embeddings", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatGemini)
		})
		httpRouter.POST("/models/*path", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatGemini)
		})

		// other relay routes
		httpRouter.POST("/moderations", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatOpenAI)
		})

		// not implemented
		httpRouter.POST("/images/variations", controller.RelayNotImplemented)
		httpRouter.GET("/files", controller.RelayNotImplemented)
		httpRouter.POST("/files", controller.RelayNotImplemented)
		httpRouter.DELETE("/files/:id", controller.RelayNotImplemented)
		httpRouter.GET("/files/:id/content", controller.RelayNotImplemented)
		httpRouter.POST("/fine-tunes", controller.RelayNotImplemented)
		httpRouter.GET("/fine-tunes", controller.RelayNotImplemented)
		httpRouter.GET("/fine-tunes/:id", controller.RelayNotImplemented)
		httpRouter.POST("/fine-tunes/:id/cancel", controller.RelayNotImplemented)
		httpRouter.GET("/fine-tunes/:id/events", controller.RelayNotImplemented)
		httpRouter.DELETE("/models/:model", controller.RelayNotImplemented)
	}

	// NovelAI native image routes at NovelAI's own paths, behind the same
	// chain as the /v1 relay routes. Other /ai/* paths stay unregistered and
	// answer 404, so nothing reaches an upstream unbilled.
	novelAIRouter := router.Group("")
	novelAIRouter.Use(middleware.RouteTag("relay"))
	novelAIRouter.Use(middleware.SystemPerformanceCheck())
	novelAIRouter.Use(middleware.TokenAuth())
	novelAIRouter.Use(middleware.TokenRateLimit(), middleware.ModelRequestRateLimit())
	novelAIRouter.Use(middleware.Distribute(), middleware.PerModelRequestRateLimit())
	registerNovelAIImageRoutes(novelAIRouter)

	relayMjRouter := router.Group("/mj")
	relayMjRouter.Use(middleware.RouteTag("relay"))
	relayMjRouter.Use(middleware.SystemPerformanceCheck())
	registerMjRouterGroup(relayMjRouter)

	relayMjModeRouter := router.Group("/:mode/mj")
	relayMjModeRouter.Use(middleware.RouteTag("relay"))
	relayMjModeRouter.Use(middleware.SystemPerformanceCheck())
	registerMjRouterGroup(relayMjModeRouter)
	//relayMjRouter.Use()

	relayGeminiRouter := router.Group("/v1beta")
	// :countTokens is not implemented. Answer it like an unregistered route
	// before auth/channel selection instead of silently relaying it as
	// generateContent (#7283).
	relayGeminiRouter.Use(func(c *gin.Context) {
		if strings.HasSuffix(c.Request.URL.Path, ":countTokens") {
			controller.RelayNotFound(c)
			c.Abort()
		}
	})
	// Veo's :predictLongRunning goes to the plugin route that declares it (the
	// google plugin's POST /v1beta/models/:model) before this group's auth,
	// rate limit and channel selection; without one it stays with the relay.
	relayGeminiRouter.Use(func(c *gin.Context) {
		if strings.HasSuffix(c.Request.URL.Path, ":predictLongRunning") {
			defaultPluginDispatcher.dispatch(c)
		}
	})
	relayGeminiRouter.Use(middleware.RouteTag("relay"))
	relayGeminiRouter.Use(middleware.SystemPerformanceCheck())
	relayGeminiRouter.Use(middleware.TokenAuth())
	relayGeminiRouter.Use(middleware.TokenRateLimit(), middleware.ModelRequestRateLimit())
	relayGeminiRouter.Use(middleware.Distribute())
	relayGeminiRouter.Use(middleware.PerModelRequestRateLimit())
	{
		// Gemini API 路径格式: /v1beta/models/{model_name}:{action}
		relayGeminiRouter.POST("/models/*path", func(c *gin.Context) {
			controller.Relay(c, types.RelayFormatGemini)
		})
	}
}

func registerNovelAIImageRoutes(group *gin.RouterGroup) {
	for _, path := range []string{relayconstant.NovelAIGenerateImagePath, relayconstant.NovelAIGenerateImageStreamPath} {
		group.POST(path, func(c *gin.Context) {
			controller.Relay(c, relayconstant.RelayFormatNovelAI)
		})
	}
}

func registerMjRouterGroup(relayMjRouter *gin.RouterGroup) {
	relayMjRouter.GET("/image/:id", relay.RelayMidjourneyImage)
	relayMjRouter.Use(middleware.NoSharedCache(), middleware.TokenAuth())
	taskReadRouter := relayMjRouter.Group("", middleware.Distribute())
	{
		taskReadRouter.GET("/task/:id/fetch", controller.RelayMidjourney)
		taskReadRouter.GET("/task/:id/image-seed", controller.RelayMidjourney)
		taskReadRouter.POST("/task/list-by-condition", controller.RelayMidjourney)
	}
	submitRouter := relayMjRouter.Group("", middleware.TokenRateLimit(), middleware.Distribute())
	{
		submitRouter.POST("/submit/action", controller.RelayMidjourney)
		submitRouter.POST("/submit/shorten", controller.RelayMidjourney)
		submitRouter.POST("/submit/modal", controller.RelayMidjourney)
		submitRouter.POST("/submit/imagine", controller.RelayMidjourney)
		submitRouter.POST("/submit/change", controller.RelayMidjourney)
		submitRouter.POST("/submit/simple-change", controller.RelayMidjourney)
		submitRouter.POST("/submit/describe", controller.RelayMidjourney)
		submitRouter.POST("/submit/blend", controller.RelayMidjourney)
		submitRouter.POST("/submit/edits", controller.RelayMidjourney)
		submitRouter.POST("/submit/video", controller.RelayMidjourney)
		//submitRouter.POST("/notify", controller.RelayMidjourney)
		submitRouter.POST("/insight-face/swap", controller.RelayMidjourney)
		submitRouter.POST("/submit/upload-discord-images", controller.RelayMidjourney)
	}
}
