package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relay"
	"github.com/QuantumNous/new-api/relay/channel/novelai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/fingerprint"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/MoeForge/moego/ojson"
	"github.com/samber/lo"

	"github.com/gin-gonic/gin"
)

type testResult struct {
	model          string
	upstreamStatus int
	context        *gin.Context
	localErr       error
	newAPIError    *types.NewAPIError
	unsupported    bool
}

func normalizeChannelTestEndpoint(channel *model.Channel, endpointType string) string {
	normalized := strings.TrimSpace(endpointType)
	if normalized != "" {
		return normalized
	}
	if channel != nil && channel.Type == constant.ChannelTypeCodex {
		return string(constant.EndpointTypeOpenAIResponse)
	}
	return normalized
}

// providerTestEndpoints are the endpoints a task plugin channel test tries when
// its plugin's relay routes do not serve the default one, in this order.
var providerTestEndpoints = []constant.EndpointType{
	constant.EndpointTypeOpenAI,
	constant.EndpointTypeOpenAIResponse,
	constant.EndpointTypeAnthropic,
	constant.EndpointTypeGemini,
	constant.EndpointTypeEmbeddings,
	constant.EndpointTypeJinaRerank,
	constant.EndpointTypeImageGeneration,
}

// providerTestEndpoint prefers the usual endpoint when available, then the
// first enabled protocol that can probe this specific model.
func providerTestEndpoint(routes dto.AdvancedCustomConfig, requestPath, model string) constant.EndpointType {
	var fallback constant.EndpointType
	for _, endpoint := range providerTestEndpoints {
		info, _ := common.GetDefaultEndpointInfo(endpoint)
		path := strings.ReplaceAll(info.Path, "{model}", model)
		if _, served := routes.MatchPathForModel(path, model); !served {
			continue
		}
		if path == requestPath {
			return endpoint
		}
		if fallback == "" {
			fallback = endpoint
		}
	}
	return fallback
}

func unsupportedChannelTest(c *gin.Context, reason string) testResult {
	return testResult{context: c, localErr: common.NewMessage(reason), unsupported: true}
}

func resolveChannelTestUserID(c *gin.Context) (int, error) {
	if c != nil {
		if userID := c.GetInt("id"); userID > 0 {
			return userID, nil
		}
	}

	var rootUser model.User
	if err := model.DB.Select("id").Where("role = ?", common.RoleRootUser).First(&rootUser).Error; err != nil {
		return 0, fmt.Errorf("failed to resolve channel test user: %w", err)
	}
	if rootUser.Id == 0 {
		return 0, errors.New("failed to resolve channel test user")
	}
	return rootUser.Id, nil
}

// unsupportedTestChannelTypes are the channel types a fingerprint channel probe
// refuses, unless a task plugin channel's plugin has relay routes, and a
// channel test unless it can make an image through the channel's plugin.
var unsupportedTestChannelTypes = []int{
	constant.ChannelTypeMidjourney,
	constant.ChannelTypeMidjourneyPlus,
	constant.ChannelTypeSunoAPI,
	constant.ChannelTypeKling,
	constant.ChannelTypeJimeng,
	constant.ChannelTypeDoubaoVideo,
	constant.ChannelTypeVidu,
	constant.ChannelTypeTaskPlugin,
}

func testChannel(ctx context.Context, channel *model.Channel, testUserID int, testModel string, endpointType string, isStream bool) testResult {
	return runChannelTest(ctx, channel, testUserID, testModel, endpointType, isStream, true)
}

func resolveChannelTestModel(channel *model.Channel, requested string) string {
	if name := strings.TrimSpace(requested); name != "" {
		return name
	}
	if channel.TestModel != nil {
		if name := strings.TrimSpace(*channel.TestModel); name != "" {
			return name
		}
	}
	for modelName := range strings.SplitSeq(channel.Models, ",") {
		if name := strings.TrimSpace(modelName); name != "" {
			return name
		}
	}
	return "gpt-4o-mini"
}

func runChannelTest(ctx context.Context, channel *model.Channel, testUserID int, testModel, endpointType string, isStream, manual bool) (outcome testResult) {
	if ctx == nil {
		ctx = context.Background()
	}
	tik := time.Now()
	// A task plugin channel whose plugin has relay routes tests like an
	// Advanced Custom channel.
	generation := jsplugin.DefaultRegistry.Generation()
	var plugin *jsplugin.LoadedPlugin
	if channel.Type == constant.ChannelTypeTaskPlugin {
		plugin, _ = generation.Get(channel.GetSetting().TaskPluginKey)
	}
	bound := plugin != nil
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	testModel = resolveChannelTestModel(channel, testModel)
	// The relay may map the requested name before contacting the upstream.
	defer func() { outcome.model = testModel }()
	if channel.Type == constant.ChannelTypeTaskPlugin && !bound {
		return unsupportedChannelTest(c, "No supported test endpoint is enabled for this model.")
	}

	endpointType = normalizeChannelTestEndpoint(channel, endpointType)

	requestPath := "/v1/chat/completions"

	// 如果指定了端点类型，使用指定的端点类型
	if endpointType != "" {
		if endpointInfo, ok := common.GetDefaultEndpointInfo(constant.EndpointType(endpointType)); ok {
			requestPath = endpointInfo.Path
		}
	} else {
		// 如果没有指定端点类型，使用原有的自动检测逻辑

		if strings.Contains(strings.ToLower(testModel), "rerank") {
			requestPath = "/v1/rerank"
		}

		// 先判断是否为 Embedding 模型
		if strings.Contains(strings.ToLower(testModel), "embedding") ||
			strings.HasPrefix(testModel, "m3e") || // m3e 系列模型
			strings.Contains(testModel, "bge-") || // bge 系列模型
			strings.Contains(testModel, "embed") ||
			channel.Type == constant.ChannelTypeMokaAI { // 其他 embedding 模型
			requestPath = "/v1/embeddings" // 修改请求路径
		}

		// VolcEngine 图像生成模型
		if channel.Type == constant.ChannelTypeVolcEngine && strings.Contains(testModel, "seedream") {
			requestPath = "/v1/images/generations"
			endpointType = string(constant.EndpointTypeImageGeneration)
		}

		// responses-only models
		if strings.Contains(strings.ToLower(testModel), "codex") {
			requestPath = "/v1/responses"
		}

	}
	// Apply the relay policy only to the automatic Chat default. An explicit
	// endpoint tests that protocol even when the relay would convert it.
	if endpointType == "" && !bound && requestPath == "/v1/chat/completions" &&
		!model_setting.GetGlobalSettings().PassThroughRequestEnabled &&
		service.ShouldChatCompletionsUseResponsesGlobal(channel.Id, channel.Type, testModel) &&
		!channel.GetSetting().PassThroughBodyEnabled {
		endpointType = string(constant.EndpointTypeOpenAIResponse)
		requestPath = "/v1/responses"
	}
	// A generic chat relay may accept every string, including a task model.
	// Resolve model-specific routes before trying the provider's fallback.
	var providerRoutes dto.AdvancedCustomConfig
	if bound {
		_, declared, known := model.ResolveTaskPluginModel(generation, testModel, plugin.Meta.Models)
		providerRoutes.Routes = jsplugin.ModelRelayRoutes(plugin.Meta, channel.GetOtherSettings().PluginRoutes, testModel, declared)
		if endpointType == "" {
			endpoint := providerTestEndpoint(providerRoutes, requestPath, testModel)
			task, _ := jsplugin.TaskModelBinding(plugin.Meta, declared)
			if endpoint == "" && known && task {
				if !slices.Contains(imageGenerationModels(plugin.Meta), declared) {
					return unsupportedChannelTest(c, "Channel tests only support synchronous image generation for task endpoints")
				}
				endpoint = constant.EndpointTypeImageGeneration
			}
			endpointType = string(endpoint)
		}
		info, ok := common.GetDefaultEndpointInfo(constant.EndpointType(endpointType))
		if !ok {
			return unsupportedChannelTest(c, "No supported test endpoint is enabled for this model.")
		}
		requestPath = strings.ReplaceAll(info.Path, "{model}", testModel)
	}
	// Gemini 原生流式通过 URL action（:streamGenerateContent）表达而非请求体字段，
	// GeminiChatRequest.IsStream 依据请求 URL 判定，合成请求路径需与生产入口保持一致
	if isStream && constant.EndpointType(endpointType) == constant.EndpointTypeGemini {
		requestPath = strings.Replace(requestPath, ":generateContent", ":streamGenerateContent", 1)
	}
	// Resolve the same endpoint and binding as distribution, but keep the
	// administrator's selected channel. Only an image probe can use the task
	// adapter. Do not turn automatic health checks into new task submissions.
	endpoint, matched := middleware.LookupTaskPluginEndpoint(generation, http.MethodPost, requestPath, testModel)
	taskImage := false
	if matched {
		setting := channel.GetSetting()
		for _, candidate := range endpoint.Candidates {
			if !model.ChannelServesTaskPlugin(channel.Type, setting, candidate.Plugin) {
				continue
			}
			if candidate.Protocol != jsplugin.ProtocolOpenAIImage || (!manual && bound) {
				return unsupportedChannelTest(c, "Channel tests only support synchronous image generation for task endpoints")
			}
			endpoint.Plugin, endpoint.Protocol, endpoint.Operation = candidate.Plugin, candidate.Protocol, candidate.Operation
			endpoint.Candidates = []jsplugin.ProtocolBinding{candidate}
			taskImage = true
			break
		}
		if !taskImage {
			c.Set(jsplugin.ContextKeyRelayEndpoint, endpoint)
		}
	}
	if bound && !taskImage {
		if _, ok := providerRoutes.MatchPathForModel(requestPath, testModel); !ok {
			return unsupportedChannelTest(c, "This model does not support the selected endpoint. Choose Auto detect.")
		}
	}
	if lo.Contains(unsupportedTestChannelTypes, channel.Type) && !bound && !taskImage {
		channelTypeName := constant.GetChannelTypeName(channel.Type)
		return testResult{
			context:     c,
			localErr:    fmt.Errorf("%s channel test is not supported", channelTypeName),
			unsupported: true,
		}
	}
	if setup := setUpChannelTestContext(ctx, c, channel, testUserID, testModel, requestPath, nil); setup.localErr != nil {
		return setup
	}

	if channel.Type == constant.ChannelTypeNovelAI {
		// A test generation would spend Anlas on every manual and automatic
		// test, so a NovelAI channel is tested by reading its account with
		// the selected key, which is free. A rejected key fails with the
		// upstream status, which the automatic disable rules act on.
		key := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
		// The console shows what the test read of the key's account.
		subscription, accountErr := novelai.FetchSubscription(ctx, channel.GetBaseURL(), key, channel.GetSetting(), channel.GetHeaderOverride())
		if accountErr != nil {
			recordNovelAIChannelTest(c, channel, key, nil, accountErr)
			return testResult{
				context:     c,
				localErr:    accountErr,
				newAPIError: accountErr,
			}
		}
		recordNovelAIChannelTest(c, channel, key, subscription, nil)
		return testResult{context: c}
	}

	// Determine relay format based on endpoint type or request path
	var relayFormat types.RelayFormat
	if endpointType != "" {
		// 根据指定的端点类型设置 relayFormat
		switch constant.EndpointType(endpointType) {
		case constant.EndpointTypeOpenAI:
			relayFormat = types.RelayFormatOpenAI
		case constant.EndpointTypeOpenAIResponse:
			relayFormat = types.RelayFormatOpenAIResponses
		case constant.EndpointTypeOpenAIResponseCompact:
			relayFormat = types.RelayFormatOpenAIResponsesCompaction
		case constant.EndpointTypeAnthropic:
			relayFormat = types.RelayFormatClaude
		case constant.EndpointTypeGemini:
			relayFormat = types.RelayFormatGemini
		case constant.EndpointTypeJinaRerank:
			relayFormat = types.RelayFormatRerank
		case constant.EndpointTypeImageGeneration:
			relayFormat = types.RelayFormatOpenAIImage
		case constant.EndpointTypeEmbeddings:
			relayFormat = types.RelayFormatEmbedding
		default:
			relayFormat = types.RelayFormatOpenAI
		}
	} else {
		// 根据请求路径自动检测
		relayFormat = types.RelayFormatOpenAI
		if c.Request.URL.Path == "/v1/embeddings" {
			relayFormat = types.RelayFormatEmbedding
		}
		if c.Request.URL.Path == "/v1/images/generations" {
			relayFormat = types.RelayFormatOpenAIImage
		}
		if c.Request.URL.Path == "/v1/messages" {
			relayFormat = types.RelayFormatClaude
		}
		if strings.Contains(c.Request.URL.Path, "/v1beta/models") {
			relayFormat = types.RelayFormatGemini
		}
		if c.Request.URL.Path == "/v1/rerank" || c.Request.URL.Path == "/rerank" {
			relayFormat = types.RelayFormatRerank
		}
		if c.Request.URL.Path == "/v1/responses" {
			relayFormat = types.RelayFormatOpenAIResponses
		}
		if strings.HasPrefix(c.Request.URL.Path, "/v1/responses/compact") {
			relayFormat = types.RelayFormatOpenAIResponsesCompaction
		}
	}

	request := buildTestRequest(testModel, endpointType, channel, isStream)

	if taskImage {
		image, ok := request.(*dto.ImageRequest)
		if !ok {
			return testResult{context: c, localErr: errors.New("The task plugin rejected the channel test request")}
		}
		return testTaskImageChannel(c, channel, testUserID, image, endpoint, tik)
	}
	ex, exchanged := exchangeWithChannel(c, channel, relayFormat, request, endpointType, false)
	if ex.info != nil {
		testModel = ex.info.UpstreamModelName
	}
	if exchanged.localErr != nil {
		return exchanged
	}
	usage, usageErr := coerceTestUsage(ex.usage, isStream, ex.info.GetEstimatePromptTokens())
	if usageErr != nil {
		return testResult{
			context:     c,
			localErr:    usageErr,
			newAPIError: types.NewOpenAIError(usageErr, types.ErrorCodeBadResponseBody, http.StatusInternalServerError),
		}
	}
	result := w.Result()
	respBody, err := readTestResponseBody(result.Body, isStream)
	if err != nil {
		return testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError),
		}
	}
	if bodyErr := validateTestResponseBody(respBody, isStream); bodyErr != nil {
		return testResult{
			context:     c,
			localErr:    bodyErr,
			newAPIError: types.NewOpenAIError(bodyErr, types.ErrorCodeBadResponseBody, http.StatusInternalServerError),
		}
	}
	recordChannelTestLog(c, channel, testUserID, ex, usage, tik, false)
	common.SysLog(common.LogText("testing channel #%d, response: \n%s", channel.Id, string(respBody)))
	return testResult{
		context:     c,
		localErr:    nil,
		newAPIError: nil,
	}
}

// newChannelTestContext builds the gin context a channel request runs in,
// answering into w; see setUpChannelTestContext.
func newChannelTestContext(ctx context.Context, w http.ResponseWriter, channel *model.Channel,
	userID int, modelName, requestPath string, body []byte) (*gin.Context, testResult) {
	c, _ := gin.CreateTestContext(w)
	return c, setUpChannelTestContext(ctx, c, channel, userID, modelName, requestPath, body)
}

// setUpChannelTestContext gives c the request of a channel test: a POST of
// body (nil for a channel test) to requestPath by userID, with channel selected
// for modelName. It fails the way a channel test does.
func setUpChannelTestContext(ctx context.Context, c *gin.Context, channel *model.Channel,
	userID int, modelName, requestPath string, body []byte) testResult {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, requestPath, bodyReader)
	c.Request.RemoteAddr = "" // nobody sent it; httptest made up an address

	cache, err := model.GetUserCache(userID)
	if err != nil {
		return testResult{
			context:     c,
			localErr:    err,
			newAPIError: nil,
		}
	}
	cache.WriteContext(c)
	c.Set("id", userID)

	//c.Request.Header.Set("Authorization", "Bearer "+channel.Key)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("channel", channel.Type)
	c.Set("base_url", channel.GetBaseURL())
	group, _ := model.GetUserGroup(userID, false)
	c.Set("group", group)

	newAPIError := middleware.SetupContextForSelectedChannel(c, channel, modelName)
	if newAPIError != nil {
		return testResult{
			context:     c,
			localErr:    newAPIError,
			newAPIError: newAPIError,
		}
	}
	return testResult{context: c}
}

// channelExchange is one request sent through a channel's relay adaptor.
type channelExchange struct {
	info      *relaycommon.RelayInfo
	priceData hosttypes.PriceData
	// usage is the usage DoResponse returned.
	usage any
	// status is the upstream HTTP status, 0 when no response arrived; header
	// is the upstream response header.
	status int
	header http.Header
	// errorBody is a probe's non-200 upstream body, at most
	// fingerprint.MaxResponseBody+1 bytes; errorBodyErr is the error that
	// ended reading it early, if any.
	errorBody    []byte
	errorBodyErr error
	// respondedAt is when DoResponse returned.
	respondedAt time.Time
}

// exchangeWithChannel sends request through c's selected channel as a channel
// test does: relay info, billing input, model mapping, price, conversion,
// parameter override, the upstream request and the response written in the
// client format into c's writer. It returns the exchange and a testResult
// that carries the error, if any. probe is set for a fingerprint channel
// probe: no request log line, a streamed chat answer carries the usage chunk
// the client asked for (as the relay's does), and on a non-200 answer the
// body is kept in errorBody and the bad-response log line is left out, since
// its error text could echo probe text. endpointLabel names the endpoint in
// that log line.
func exchangeWithChannel(c *gin.Context, channel *model.Channel, relayFormat types.RelayFormat,
	request dto.Request, endpointLabel string, probe bool) (channelExchange, testResult) {
	var ex channelExchange
	info, err := relaycommon.GenRelayInfo(c, relayFormat, request, nil)

	if err != nil {
		return ex, testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewError(err, types.ErrorCodeGenRelayInfoFailed),
		}
	}

	ex.info = info
	info.IsChannelTest = true
	info.InitChannelMeta(c)

	err = attachTestBillingRequestInput(info, request)
	if err != nil {
		return ex, testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewError(err, types.ErrorCodeJsonMarshalFailed),
		}
	}

	err = helper.ModelMappedHelper(c, info, request)
	if err != nil {
		return ex, testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewError(err, types.ErrorCodeChannelModelMappedError),
		}
	}
	if err := helper.ApplyReasoningModelSuffix(c, info, request); err != nil {
		return ex, testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewErrorWithStatusCode(err, types.ErrorCodeConvertRequestFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry()),
		}
	}

	testModel := info.UpstreamModelName
	// 更新请求中的模型名称
	request.SetModelName(testModel)
	if chat, ok := request.(*dto.GeneralOpenAIRequest); ok && probe && relayFormat == types.RelayFormatOpenAI {
		// A probe's streamed chat answer carries the usage chunk as the
		// relay's does (relay/compatible_handler.go), unless the client
		// declined it.
		info.ShouldIncludeUsage = chat.StreamOptions == nil || chat.StreamOptions.IncludeUsage
	}

	// InitChannelMeta resolved the API type, the provider plugin one included.
	apiType := info.ApiType
	if info.RelayMode == relayconstant.RelayModeResponsesCompact &&
		!common.SupportsResponsesCompact(channel.Type, apiType) {
		return ex, testResult{
			context:     c,
			localErr:    fmt.Errorf("responses compaction test is not supported for api type %d", apiType),
			newAPIError: types.NewError(fmt.Errorf("unsupported api type: %d", apiType), types.ErrorCodeInvalidApiType),
		}
	}
	adaptor := relay.GetAdaptor(apiType)
	if adaptor == nil {
		return ex, testResult{
			context:     c,
			localErr:    fmt.Errorf("invalid api type: %d, adaptor is nil", apiType),
			newAPIError: types.NewError(fmt.Errorf("invalid api type: %d, adaptor is nil", apiType), types.ErrorCodeInvalidApiType),
		}
	}

	//// 创建一个用于日志的 info 副本，移除 ApiKey
	//logInfo := info
	//logInfo.ApiKey = ""
	if !probe {
		common.SysLog(common.LogText("testing channel %d with model %s , info %+v ", channel.Id, testModel, info.ToString()))
	}

	// The test prompt is estimated as a relay estimates it, so a test against an
	// upstream that reports no usage, or no prompt tokens, logs the prompt
	// instead of 0.
	tokenMeta := request.GetTokenCountMeta()
	promptTokens, err := service.EstimateRequestToken(c, tokenMeta, info)
	if err != nil {
		return ex, testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewError(err, types.ErrorCodeCountTokenFailed),
		}
	}
	info.SetEstimatePromptTokens(promptTokens)

	priceData, err := helper.ModelPriceHelper(c, info, promptTokens, tokenMeta)
	if err != nil {
		return ex, testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewError(err, types.ErrorCodeModelPriceError, types.ErrOptionWithStatusCode(http.StatusBadRequest)),
		}
	}

	ex.priceData = priceData

	adaptor.Init(info)

	var convertedRequest any
	// 根据 RelayMode 选择正确的转换函数
	switch info.RelayMode {
	case relayconstant.RelayModeEmbeddings:
		// Embedding 请求 - request 已经是正确的类型
		if embeddingReq, ok := request.(*dto.EmbeddingRequest); ok {
			convertedRequest, err = adaptor.ConvertEmbeddingRequest(c, info, *embeddingReq)
		} else {
			return ex, testResult{
				context:     c,
				localErr:    errors.New("invalid embedding request type"),
				newAPIError: types.NewError(errors.New("invalid embedding request type"), types.ErrorCodeConvertRequestFailed),
			}
		}
	case relayconstant.RelayModeImagesGenerations:
		// 图像生成请求 - request 已经是正确的类型
		if imageReq, ok := request.(*dto.ImageRequest); ok {
			convertedRequest, err = adaptor.ConvertImageRequest(c, info, *imageReq)
		} else {
			return ex, testResult{
				context:     c,
				localErr:    errors.New("invalid image request type"),
				newAPIError: types.NewError(errors.New("invalid image request type"), types.ErrorCodeConvertRequestFailed),
			}
		}
	case relayconstant.RelayModeRerank:
		// Rerank 请求 - request 已经是正确的类型
		if rerankReq, ok := request.(*dto.RerankRequest); ok {
			convertedRequest, err = adaptor.ConvertRerankRequest(c, info.RelayMode, *rerankReq)
		} else {
			return ex, testResult{
				context:     c,
				localErr:    errors.New("invalid rerank request type"),
				newAPIError: types.NewError(errors.New("invalid rerank request type"), types.ErrorCodeConvertRequestFailed),
			}
		}
	case relayconstant.RelayModeResponses:
		// Response 请求 - request 已经是正确的类型
		if responseReq, ok := request.(*dto.OpenAIResponsesRequest); ok {
			convertedRequest, err = adaptor.ConvertOpenAIResponsesRequest(c, info, *responseReq)
		} else {
			return ex, testResult{
				context:     c,
				localErr:    errors.New("invalid response request type"),
				newAPIError: types.NewError(errors.New("invalid response request type"), types.ErrorCodeConvertRequestFailed),
			}
		}
	case relayconstant.RelayModeResponsesCompact:
		// Response compaction request - convert to OpenAIResponsesRequest before adapting
		switch req := request.(type) {
		case *dto.OpenAIResponsesCompactionRequest:
			convertedRequest, err = adaptor.ConvertOpenAIResponsesRequest(c, info, dto.OpenAIResponsesRequest{
				Model:              req.Model,
				Input:              req.Input,
				Instructions:       req.Instructions,
				PreviousResponseID: req.PreviousResponseID,
			})
		case *dto.OpenAIResponsesRequest:
			convertedRequest, err = adaptor.ConvertOpenAIResponsesRequest(c, info, *req)
		default:
			return ex, testResult{
				context:     c,
				localErr:    errors.New("invalid response compaction request type"),
				newAPIError: types.NewError(errors.New("invalid response compaction request type"), types.ErrorCodeConvertRequestFailed),
			}
		}
	default:
		switch req := request.(type) {
		case *dto.GeneralOpenAIRequest:
			convertedRequest, err = adaptor.ConvertOpenAIRequest(c, info, req)
		case *dto.ClaudeRequest:
			convertedRequest, err = adaptor.ConvertClaudeRequest(c, info, req)
		case *dto.GeminiChatRequest:
			convertedRequest, err = adaptor.ConvertGeminiRequest(c, info, req)
		default:
			return ex, testResult{
				context:     c,
				localErr:    errors.New("invalid chat request type"),
				newAPIError: types.NewError(errors.New("invalid chat request type"), types.ErrorCodeConvertRequestFailed),
			}
		}
	}

	if err != nil {
		return ex, testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewError(err, types.ErrorCodeConvertRequestFailed),
		}
	}
	jsonData, err := common.Marshal(convertedRequest)
	if err != nil {
		return ex, testResult{
			context:     c,
			localErr:    err,
			newAPIError: types.NewError(err, types.ErrorCodeJsonMarshalFailed),
		}
	}

	//jsonData, err = relaycommon.RemoveDisabledFields(jsonData, info.ChannelOtherSettings)
	//if err != nil {
	//	return ex, testResult{
	//		context:     c,
	//		localErr:    err,
	//		newAPIError: types.NewError(err, types.ErrorCodeConvertRequestFailed),
	//	}
	//}

	if len(info.ParamOverride) > 0 {
		jsonData, err = relaycommon.ApplyParamOverrideWithRelayInfo(jsonData, info)
		if err != nil {
			if fixedErr, ok := relaycommon.AsParamOverrideReturnError(err); ok {
				return ex, testResult{
					context:     c,
					localErr:    fixedErr,
					newAPIError: relaycommon.NewAPIErrorFromParamOverride(fixedErr),
				}
			}
			return ex, testResult{
				context:     c,
				localErr:    err,
				newAPIError: types.NewError(err, types.ErrorCodeChannelParamOverrideInvalid),
			}
		}
	}

	requestBody := bytes.NewBuffer(jsonData)
	c.Request.Body = io.NopCloser(bytes.NewBuffer(jsonData))
	resp, err := adaptor.DoRequest(c, info, requestBody)
	if err != nil {
		newAPIErr := types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
		failed := testResult{context: c, localErr: newAPIErr.ForClient(), newAPIError: newAPIErr}
		if probe {
			// The model audit tells a timeout from other failures by the cause.
			failed.localErr = err
		}
		return ex, failed
	}
	var httpResp *http.Response
	if resp != nil {
		httpResp = resp.(*http.Response)
		ex.status, ex.header = httpResp.StatusCode, httpResp.Header
		if httpResp.StatusCode != http.StatusOK {
			if probe {
				// A probe gets the error body whole (bounded); the error text
				// and log line below would echo it, and it can echo probe
				// text. A read error keeps the part read.
				ex.errorBody, ex.errorBodyErr = io.ReadAll(io.LimitReader(httpResp.Body, fingerprint.MaxResponseBody+1))
				service.CloseResponseBodyGracefully(httpResp)
				httpResp.Body = http.NoBody
			}
			err := service.RelayErrorHandler(c.Request.Context(), httpResp, true)
			if !probe {
				common.SysError(common.LogText(
					"channel test bad response: channel_id=%d name=%s type=%d model=%s endpoint_type=%s status=%d err=%v",
					channel.Id,
					channel.Name,
					channel.Type,
					testModel,
					endpointLabel,
					httpResp.StatusCode,
					err,
				))
			}
			return ex, testResult{
				context:        c,
				localErr:       err,
				upstreamStatus: httpResp.StatusCode,
				newAPIError:    types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusInternalServerError),
			}
		}
	}
	usage, respErr := adaptor.DoResponse(c, httpResp, info)
	ex.usage, ex.respondedAt = usage, time.Now()
	if respErr != nil {
		return ex, testResult{
			context:     c,
			localErr:    respErr,
			newAPIError: respErr,
		}
	}
	return ex, testResult{context: c}
}

// recordChannelTestLog settles the quota of a channel test or a fingerprint
// channel probe and records its consume log (owned by userID, nothing
// charged); a probe's log carries other.fingerprint_probe. started is when the
// test began.
func recordChannelTestLog(c *gin.Context, channel *model.Channel, userID int, ex channelExchange,
	usage *dto.Usage, started time.Time, probe bool) {
	info := ex.info
	info.SetEstimatePromptTokens(usage.PromptTokens)

	quota, tieredResult := settleTestQuota(info, ex.priceData, usage)
	tok := time.Now()
	milliseconds := tok.Sub(started).Milliseconds()
	consumedTime := float64(milliseconds) / 1000.0
	other := buildTestLogOther(c, info, ex.priceData, usage, tieredResult)
	if probe {
		other.SetPublic("fingerprint_probe", true)
	}
	model.RecordConsumeLog(c, userID, model.RecordConsumeLogParams{
		ChannelId:        channel.Id,
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		ModelName:        info.OriginModelName,
		TokenName:        "Model test",
		Quota:            quota,
		Content:          []*common.Message{common.NewMessage("Model test")},
		UseTimeSeconds:   int(consumedTime),
		IsStream:         info.IsStream,
		Group:            info.UsingGroup,
		Other:            other,
	})
}

// testTaskImageChannel submits one image through the real plugin. Only an
// immediate result can be quoted here: a probe has no persisted task to poll.
func testTaskImageChannel(c *gin.Context, channel *model.Channel, userID int, image *dto.ImageRequest, endpoint jsplugin.PinnedEndpoint, started time.Time) testResult {
	image.Model = endpoint.Model
	// Let the provider choose its supported default resolution.
	image.Size = ""
	body, err := common.Marshal(image)
	if err != nil {
		return testResult{context: c, localErr: err}
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	defer common.CleanupBodyStorage(c)
	c.Set(jsplugin.ContextKeyPinnedEndpoint, endpoint)
	middleware.PrepareTaskPluginEndpoint()(c)
	if c.IsAborted() {
		return testResult{context: c, localErr: errors.New("The task plugin rejected the channel test request")}
	}
	info, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		return testResult{context: c, localErr: err, newAPIError: types.NewError(err, types.ErrorCodeGenRelayInfoFailed)}
	}
	info.IsChannelTest = true
	info.Action = c.GetString("task_action")
	result, taskErr := relay.RelayTaskSubmit(c, info)
	if taskErr != nil {
		err = errors.New(taskErr.Message)
		if taskErr.Message == "" {
			err = errors.New(taskErr.Code)
		}
		return testResult{context: c, localErr: err, newAPIError: types.NewError(err, types.ErrorCode(taskErr.Code), types.ErrOptionWithStatusCode(taskErr.StatusCode))}
	}
	if result.Immediate == nil {
		return unsupportedChannelTest(c, "Channel tests only support synchronous image generation for task endpoints")
	}
	if result.Immediate.Status != model.TaskStatusSuccess {
		return testResult{context: c, localErr: errors.New("Image generation failed during the channel test")}
	}
	model.RecordConsumeLog(c, userID, model.RecordConsumeLogParams{
		ChannelId:      channel.Id,
		ModelName:      info.OriginModelName,
		TokenName:      "Model test",
		Quota:          result.Quota,
		Content:        []*common.Message{common.NewMessage("Model test")},
		UseTimeSeconds: int(time.Since(started).Seconds()),
		Group:          info.UsingGroup,
		Other:          service.TaskConsumptionOther(c, info, nil),
	})
	return testResult{context: c}
}

func attachTestBillingRequestInput(info *relaycommon.RelayInfo, request dto.Request) error {
	if info == nil {
		return nil
	}

	input, err := helper.BuildBillingExprRequestInputFromRequest(request, info.RequestHeaders)
	if err != nil {
		return err
	}
	info.BillingRequestInput = &input
	return nil
}

func settleTestQuota(info *relaycommon.RelayInfo, priceData hosttypes.PriceData, usage *dto.Usage) (int, *billingexpr.TieredResult) {
	if usage != nil && info != nil && info.TieredBillingSnapshot != nil {
		isClaudeUsageSemantic := usage.UsageSemantic == "anthropic" || info.GetFinalRequestRelayFormat() == types.RelayFormatClaude
		usedVars := billingexpr.UsedVars(info.TieredBillingSnapshot.ExprString)
		if ok, quota, result := service.TryTieredSettle(info, service.BuildTieredTokenParams(usage, isClaudeUsageSemantic, usedVars)); ok {
			return quota, result
		}
	}

	quota := 0
	if !priceData.UsePrice {
		completionQuota := common.QuotaRound(float64(usage.CompletionTokens) * priceData.CompletionRatio)
		quota = common.QuotaRound(float64(usage.PromptTokens) + float64(completionQuota))
		quota = common.QuotaRound(float64(quota) * priceData.ModelRatio)
		if priceData.ModelRatio != 0 && quota <= 0 {
			quota = 1
		}
		return quota, nil
	}

	return common.QuotaFromFloat(priceData.ModelPrice * common.QuotaPerUnit), nil
}

func buildTestLogOther(c *gin.Context, info *relaycommon.RelayInfo, priceData hosttypes.PriceData, usage *dto.Usage, tieredResult *billingexpr.TieredResult) *model.LogOther {
	other := service.GenerateTextOtherInfo(c, info, priceData.ModelRatio, priceData.GroupRatioInfo.GroupRatio, priceData.CompletionRatio,
		usage.PromptTokensDetails.CachedTokens, priceData.CacheRatio, priceData.ModelPrice, priceData.GroupRatioInfo.GroupSpecialRatio)
	other.SetPublic("is_channel_test", true)
	if tieredResult != nil {
		service.InjectTieredBillingInfo(other, info, tieredResult)
	}
	return other
}

func coerceTestUsage(usageAny any, isStream bool, estimatePromptTokens int) (*dto.Usage, error) {
	switch u := usageAny.(type) {
	case *dto.Usage:
		return u, nil
	case dto.Usage:
		return &u, nil
	case nil:
		if !isStream {
			return nil, errors.New("usage is nil")
		}
		usage := &dto.Usage{
			PromptTokens: estimatePromptTokens,
		}
		usage.TotalTokens = usage.PromptTokens
		return usage, nil
	default:
		if !isStream {
			return nil, fmt.Errorf("invalid usage type: %T", usageAny)
		}
		usage := &dto.Usage{
			PromptTokens: estimatePromptTokens,
		}
		usage.TotalTokens = usage.PromptTokens
		return usage, nil
	}
}

func readTestResponseBody(body io.ReadCloser, isStream bool) ([]byte, error) {
	defer func() { _ = body.Close() }()
	const maxStreamLogBytes = 8 << 10
	if isStream {
		return io.ReadAll(io.LimitReader(body, maxStreamLogBytes))
	}
	return io.ReadAll(body)
}

func detectErrorFromTestResponseBody(respBody []byte) error {
	b := bytes.TrimSpace(respBody)
	if len(b) == 0 {
		return nil
	}
	if message := detectErrorMessageFromJSONBytes(b); message != "" {
		return fmt.Errorf("upstream error: %s", message)
	}

	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
			continue
		}
		if message := detectErrorMessageFromJSONBytes(payload); message != "" {
			return fmt.Errorf("upstream error: %s", message)
		}
	}

	return nil
}

func validateStreamTestResponseBody(respBody []byte) error {
	b := bytes.TrimSpace(respBody)
	if len(b) == 0 {
		return errors.New("stream response body is empty")
	}

	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
			continue
		}

		return nil
	}

	return errors.New("stream response body does not contain a valid stream event")
}

func validateTestResponseBody(respBody []byte, isStream bool) error {
	if bodyErr := detectErrorFromTestResponseBody(respBody); bodyErr != nil {
		return bodyErr
	}
	if isStream {
		return validateStreamTestResponseBody(respBody)
	}
	return nil
}

func shouldUseStreamForAutomaticChannelTest(channel *model.Channel) bool {
	return channel != nil && channel.Type == constant.ChannelTypeCodex
}

func detectErrorMessageFromJSONBytes(jsonBytes []byte) string {
	if len(jsonBytes) == 0 {
		return ""
	}
	if jsonBytes[0] != '{' && jsonBytes[0] != '[' {
		return ""
	}
	errVal := ojson.GetBytes(jsonBytes, "error")
	if !errVal.Exists() || errVal.Type == ojson.Null {
		return ""
	}

	message := ojson.GetBytes(jsonBytes, "error.message").String()
	if message == "" {
		message = ojson.GetBytes(jsonBytes, "error.error.message").String()
	}
	if message == "" && errVal.Type == ojson.String {
		message = errVal.String()
	}
	if message == "" {
		message = errVal.Raw
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return "upstream returned error payload"
	}
	return message
}

func buildTestRequest(model string, endpointType string, channel *model.Channel, isStream bool) dto.Request {
	testResponsesInput := json.RawMessage(`[{"role":"user","content":"hi"}]`)

	// 根据端点类型构建不同的测试请求
	if endpointType != "" {
		switch constant.EndpointType(endpointType) {
		case constant.EndpointTypeEmbeddings:
			// 返回 EmbeddingRequest
			return &dto.EmbeddingRequest{
				Model: model,
				Input: []any{"hello world"},
			}
		case constant.EndpointTypeImageGeneration:
			// 返回 ImageRequest
			return &dto.ImageRequest{
				Model:  model,
				Prompt: "a cute cat",
				N:      lo.ToPtr(uint(1)),
				Size:   "1024x1024",
			}
		case constant.EndpointTypeJinaRerank:
			// 返回 RerankRequest
			return &dto.RerankRequest{
				Model:     model,
				Query:     "What is Deep Learning?",
				Documents: []any{"Deep Learning is a subset of machine learning.", "Machine learning is a field of artificial intelligence."},
				TopN:      lo.ToPtr(2),
			}
		case constant.EndpointTypeOpenAIResponse:
			// 返回 OpenAIResponsesRequest
			return &dto.OpenAIResponsesRequest{
				Model:  model,
				Input:  json.RawMessage(`[{"role":"user","content":"hi"}]`),
				Stream: lo.ToPtr(isStream),
			}
		case constant.EndpointTypeOpenAIResponseCompact:
			// 返回 OpenAIResponsesCompactionRequest
			return &dto.OpenAIResponsesCompactionRequest{
				Model: model,
				Input: testResponsesInput,
			}
		case constant.EndpointTypeAnthropic:
			return &dto.ClaudeRequest{
				Model:     model,
				Stream:    lo.ToPtr(isStream),
				MaxTokens: lo.ToPtr(uint(16)),
				Messages: []dto.ClaudeMessage{
					{
						Role:    "user",
						Content: "hi",
					},
				},
			}
		case constant.EndpointTypeGemini:
			return &dto.GeminiChatRequest{
				Contents: []dto.GeminiChatContent{
					{
						Role:  "user",
						Parts: []dto.GeminiPart{{Text: "hi"}},
					},
				},
				GenerationConfig: dto.GeminiChatGenerationConfig{
					MaxOutputTokens: lo.ToPtr(uint(3000)),
				},
			}
		case constant.EndpointTypeOpenAI:
			req := &dto.GeneralOpenAIRequest{
				Model:  model,
				Stream: lo.ToPtr(isStream),
				Messages: []dto.Message{
					{
						Role:    "user",
						Content: "hi",
					},
				},
				MaxTokens: lo.ToPtr(uint(16)),
			}
			if isStream {
				req.StreamOptions = &dto.StreamOptions{IncludeUsage: true}
			}
			return req
		}
	}

	// 自动检测逻辑（保持原有行为）
	if strings.Contains(strings.ToLower(model), "rerank") {
		return &dto.RerankRequest{
			Model:     model,
			Query:     "What is Deep Learning?",
			Documents: []any{"Deep Learning is a subset of machine learning.", "Machine learning is a field of artificial intelligence."},
			TopN:      lo.ToPtr(2),
		}
	}

	// 先判断是否为 Embedding 模型
	if strings.Contains(strings.ToLower(model), "embedding") ||
		strings.HasPrefix(model, "m3e") ||
		strings.Contains(model, "bge-") {
		// 返回 EmbeddingRequest
		return &dto.EmbeddingRequest{
			Model: model,
			Input: []any{"hello world"},
		}
	}

	// Responses-only models (e.g. codex series)
	if strings.Contains(strings.ToLower(model), "codex") {
		return &dto.OpenAIResponsesRequest{
			Model:  model,
			Input:  json.RawMessage(`[{"role":"user","content":"hi"}]`),
			Stream: lo.ToPtr(isStream),
		}
	}

	// Chat/Completion 请求 - 返回 GeneralOpenAIRequest
	testRequest := &dto.GeneralOpenAIRequest{
		Model:  model,
		Stream: lo.ToPtr(isStream),
		Messages: []dto.Message{
			{
				Role:    "user",
				Content: "hi",
			},
		},
	}
	if isStream {
		testRequest.StreamOptions = &dto.StreamOptions{IncludeUsage: true}
	}

	if dto.IsOpenAIReasoningOModel(model) {
		testRequest.MaxCompletionTokens = lo.ToPtr(uint(16))
	} else if strings.Contains(model, "thinking") {
		if !strings.Contains(model, "claude") {
			testRequest.MaxTokens = lo.ToPtr(uint(50))
		}
	} else if strings.Contains(model, "gemini") {
		testRequest.MaxTokens = lo.ToPtr(uint(3000))
	} else {
		testRequest.MaxTokens = lo.ToPtr(uint(16))
	}

	return testRequest
}

func TestChannel(c *gin.Context) {
	channelId, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	channel, err := model.CacheGetChannel(channelId)
	if err != nil {
		channel, err = model.GetChannelById(channelId, true)
		if err != nil {
			common.ApiError(c, err)
			return
		}
	}
	//defer func() {
	//	if channel.ChannelInfo.IsMultiKey {
	//		go func() { _ = channel.SaveChannelInfo() }()
	//	}
	//}()
	testModel := c.Query("model")
	endpointType := c.Query("endpoint_type")
	isStream, _ := strconv.ParseBool(c.Query("stream"))
	testUserID, err := resolveChannelTestUserID(c)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	tik := time.Now()
	requestCtx := context.Background()
	if c.Request != nil {
		requestCtx = c.Request.Context()
	}
	result := testChannel(requestCtx, channel, testUserID, testModel, endpointType, isStream)
	milliseconds := time.Since(tik).Milliseconds()
	// The test of an enabled channel is a sample of the model square's status,
	// shown on this node within seconds.
	if channel.Status == common.ChannelStatusEnabled && requestCtx.Err() == nil && recordChannelTestPerf(channel, result, milliseconds) {
		clearSummaryCacheAfterChannelTest()
	}
	// A failure that is a web console message (a NovelAI account error) also
	// carries message_key and message_params, which the console translates.
	if result.localErr != nil {
		fields := gin.H{"time": 0.0}
		if result.unsupported {
			fields["error_code"] = "channel_test_unsupported"
		} else if result.newAPIError != nil {
			fields["error_code"] = result.newAPIError.GetErrorCode()
		}
		common.ApiErrorStatus(c, http.StatusOK, result.localErr, fields)
		return
	}
	go channel.UpdateResponseTime(milliseconds)
	consumedTime := float64(milliseconds) / 1000.0
	if result.newAPIError != nil {
		common.ApiErrorStatus(c, http.StatusOK, result.newAPIError, gin.H{"time": consumedTime, "error_code": result.newAPIError.GetErrorCode()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"time":    consumedTime,
	})
}

// channelTestSummary records the outcome of one channel test cycle so the
// system task can persist a per-run result for history.
type channelTestSummary struct {
	StartedAt        int64                    `json:"started_at,omitempty"`
	Tested           int                      `json:"tested"`
	Succeeded        int                      `json:"succeeded"`
	Failed           int                      `json:"failed"`
	Disabled         int                      `json:"disabled"`
	Enabled          int                      `json:"enabled"`
	RecoveryFailures []channelRecoveryFailure `json:"recovery_failures,omitempty"`
	OmittedFailures  int                      `json:"omitted_failures,omitempty"`
}

// System task results are TEXT on MySQL. Bound both the number of entries and
// the encoded model names, and never persist provider error bodies or keys.
const maxRecoveryFailures = 50

type channelRecoveryFailure struct {
	ChannelID   int    `json:"channel_id"`
	Model       string `json:"model"`
	Reason      string `json:"reason"`
	StatusCode  int    `json:"status_code,omitempty"`
	ElapsedMS   int64  `json:"elapsed_ms"`
	ThresholdMS int64  `json:"threshold_ms,omitempty"`
}

// channelTestMinTimeout is how long the automatic test of one channel may take
// at least. Tests lower it.
var channelTestMinTimeout = 2 * time.Minute

// channelTestTimeout bounds the automatic test of one channel: an upstream that
// takes the request and stays silent would hold up all channels after it, for
// half an hour or without end. It is above the response time that disables a
// channel, so that the longer test an administrator allows there still ends.
func channelTestTimeout() time.Duration {
	return max(channelTestMinTimeout, time.Duration((common.ChannelDisableThreshold+10)*float64(time.Second)))
}

func testChannelForHealthCheck(ctx context.Context, channel *model.Channel, testUserID int, allowDisable bool, disableThreshold int64) channelTestSummary {
	timeout := channelTestTimeout()
	testCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tik := time.Now()
	result := runChannelTest(testCtx, channel, testUserID, "", "", shouldUseStreamForAutomaticChannelTest(channel), false)
	milliseconds := time.Since(tik).Milliseconds()
	// The task lost its lease: nothing is known about this channel.
	if ctx.Err() != nil {
		return channelTestSummary{}
	}
	if testCtx.Err() != nil {
		// Whatever the upstream sent until then is no complete answer.
		result.localErr = fmt.Errorf("the channel did not finish the test within %s", timeout)
		result.newAPIError = types.NewOpenAIError(result.localErr, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
	}
	// Only channels enabled when tested feed the model square's status: an
	// automatically disabled channel serves no user.
	if channel.Status == common.ChannelStatusEnabled {
		recordChannelTestPerf(channel, result, milliseconds)
	}
	return applyChannelHealthCheck(channel, result, milliseconds, allowDisable, disableThreshold)
}

func applyChannelHealthCheck(channel *model.Channel, result testResult, milliseconds int64, allowDisable bool, disableThreshold int64) channelTestSummary {
	summary := channelTestSummary{}
	apiErr := result.newAPIError
	// A test that failed on this server, such as on the lookup of the test
	// user, says nothing about the channel, however long it took.
	local := apiErr == nil && result.localErr != nil
	slow := common.AutomaticDisableChannelEnabled && disableThreshold > 0 && milliseconds > disableThreshold && !local
	if !result.unsupported {
		if !local {
			defer channel.UpdateResponseTime(milliseconds)
		}
		summary.Tested++
		if apiErr != nil || result.localErr != nil || slow {
			summary.Failed++
		} else {
			summary.Succeeded++
		}
	}

	var usingKey string
	if result.context != nil {
		usingKey = common.GetContextKeyString(result.context, constant.ContextKeyChannelKey)
	}
	if channel.Status == common.ChannelStatusAutoDisabled {
		failure := channelRecoveryFailure{
			ChannelID: channel.Id, Model: result.model, ElapsedMS: milliseconds,
		}
		switch {
		case result.unsupported:
			failure.Reason = "unsupported"
		case apiErr != nil:
			failure.Reason = service.RelayErrorSource(apiErr)
			failure.StatusCode = result.upstreamStatus
		case local:
			failure.Reason = "local"
		case slow:
			failure.Reason = "slow"
			failure.ThresholdMS = disableThreshold
		case !service.ShouldEnableChannel(nil, channel.Status):
			failure.Reason = "disabled"
		case !service.EnableChannel(channel.Id, usingKey, channel.Name):
			failure.Reason = "unchanged"
		default:
			summary.Enabled++
		}
		if failure.Reason != "" {
			if len(failure.Model) > 128 {
				failure.Model = strings.ToValidUTF8(failure.Model[:128], "") + "…"
			}
			summary.RecoveryFailures = []channelRecoveryFailure{failure}
		}
	}

	if result.unsupported || !allowDisable || channel.Status != common.ChannelStatusEnabled || !channel.GetAutoBan() {
		return summary
	}
	if !service.ShouldDisableChannel(apiErr) {
		if !slow {
			return summary
		}
		err := errors.New(i18n.Translate("", i18n.MsgChannelResponseTimeExceeded, map[string]any{
			"Seconds":   fmt.Sprintf("%.2f", float64(milliseconds)/1000.0),
			"Threshold": fmt.Sprintf("%.2f", float64(disableThreshold)/1000.0),
		}))
		apiErr = types.NewOpenAIError(err, types.ErrorCodeChannelResponseTimeExceeded, http.StatusRequestTimeout)
	}
	// The channel test is the administrator's own request: its error log keeps
	// the upstream's answer even on a channel that hides upstream balance errors
	// from users.
	processChannelError(result.context, *types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey, usingKey, channel.GetAutoBan()), apiErr, nil, nil)
	summary.Disabled++
	return summary
}

// runChannelTestRecovered runs one channel test inside a worker goroutine,
// outside gin's recovery: a panic in the relay pipeline is logged and counted
// as a failed test instead of exiting the whole process.
func runChannelTestRecovered(ctx context.Context, channel *model.Channel, run func(context.Context, *model.Channel) channelTestSummary) (summary channelTestSummary) {
	defer func() {
		if r := recover(); r != nil {
			common.SysError(common.LogText("channel #%d test panicked: %v\n%s", channel.Id, r, string(debug.Stack())))
			summary = channelTestSummary{Tested: 1, Failed: 1}
		}
	}()
	return run(ctx, channel)
}

// runChannelTestWorkers executes independent channel tests with bounded
// concurrency. Results and progress are reduced by the caller goroutine, so
// summary counts and the progress reporter remain serialized.
func runChannelTestWorkers(
	ctx context.Context,
	channels []*model.Channel,
	concurrency int,
	run func(context.Context, *model.Channel) channelTestSummary,
	report func(processed, total int),
) channelTestSummary {
	if ctx == nil {
		ctx = context.Background()
	}
	total := len(channels)
	if report != nil {
		report(0, total)
	}
	if total == 0 {
		return channelTestSummary{}
	}

	workerCount := min(operation_setting.NormalizeChannelTestConcurrency(concurrency), total)
	jobs := make(chan *model.Channel)
	results := make(chan channelTestSummary)

	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case channel, ok := <-jobs:
					if !ok {
						return
					}
					if ctx.Err() != nil {
						return
					}

					result := channelTestSummary{}
					if channel != nil && channel.Status != common.ChannelStatusManuallyDisabled {
						result = runChannelTestRecovered(ctx, channel, run)
					}

					results <- result

					if common.RequestInterval > 0 {
						select {
						case <-ctx.Done():
							return
						case <-time.After(common.RequestInterval):
						}
					}
				}
			}
		}()
	}

	go func() {
		defer close(jobs)
		for _, channel := range channels {
			select {
			case <-ctx.Done():
				return
			case jobs <- channel:
			}
		}
	}()

	go func() {
		workers.Wait()
		close(results)
	}()

	summary := channelTestSummary{}
	processed := 0
	for result := range results {
		summary.Tested += result.Tested
		summary.Succeeded += result.Succeeded
		summary.Failed += result.Failed
		summary.Disabled += result.Disabled
		summary.Enabled += result.Enabled
		for _, failure := range result.RecoveryFailures {
			if len(summary.RecoveryFailures) < maxRecoveryFailures {
				summary.RecoveryFailures = append(summary.RecoveryFailures, failure)
			} else {
				summary.OmittedFailures++
			}
		}
		processed++
		if report != nil && ctx.Err() == nil {
			report(processed, total)
		}
	}
	return summary
}

// performChannelTests runs channel health checks with the configured bounded
// concurrency and honors cancellation when a system-task runner loses its
// lease.
func performChannelTests(ctx context.Context, channels []*model.Channel, testUserID int, allowDisable bool, concurrency int, report func(processed, total int)) channelTestSummary {
	if ctx == nil {
		ctx = context.Background()
	}
	disableThreshold := int64(common.ChannelDisableThreshold * 1000)
	return runChannelTestWorkers(
		ctx,
		channels,
		concurrency,
		func(ctx context.Context, channel *model.Channel) channelTestSummary {
			return testChannelForHealthCheck(ctx, channel, testUserID, allowDisable, disableThreshold)
		},
		report,
	)
}

func runChannelTestTask(ctx context.Context, payload channelTestTaskPayload, report func(processed, total int)) (channelTestSummary, error) {
	testUserID, err := resolveChannelTestUserID(nil)
	if err != nil {
		return channelTestSummary{}, err
	}
	channels, err := model.GetAllChannels(0, 0, true, false)
	if err != nil {
		return channelTestSummary{}, err
	}
	settings := operation_setting.GetMonitorSetting()
	// Scheduled runs use the current scope even if it changed while queued.
	// Manual bulk tests explicitly request all channels and have no flags.
	if payload.Mode == "" || payload.Inspect || payload.Recover {
		payload.Mode = settings.ChannelTestMode
	}
	selected := selectChannelsForAutomaticTest(channels, payload)
	allowDisable := payload.Mode != operation_setting.ChannelTestModePassiveRecovery
	summary := performChannelTests(ctx, selected, testUserID, allowDisable, settings.ChannelTestConcurrency, report)
	if payload.Notify && (ctx == nil || ctx.Err() == nil) {
		service.NotifyChannelWatchers(dto.NotifyTypeChannelTest, func(lang string) (string, string) {
			return i18n.Translate(lang, i18n.MsgChannelTestCompletedSubject), i18n.Translate(lang, i18n.MsgChannelTestCompletedContent)
		})
	}
	return summary, nil
}

func selectChannelsForAutomaticTest(channels []*model.Channel, payload channelTestTaskPayload) []*model.Channel {
	// Empty flags are the pre-split scheduled job or a manual "test all".
	if !payload.Inspect && !payload.Recover {
		payload.Inspect, payload.Recover = true, true
	}
	selected := make([]*model.Channel, 0, len(channels))
	for _, channel := range channels {
		if payload.Mode == operation_setting.ChannelTestModeAutoBanOnly && !channel.GetAutoBan() {
			continue
		}
		switch channel.Status {
		case common.ChannelStatusEnabled:
			if !payload.Inspect || payload.Mode == operation_setting.ChannelTestModePassiveRecovery {
				continue
			}
		case common.ChannelStatusAutoDisabled:
			if !payload.Recover {
				continue
			}
		default:
			continue
		}
		selected = append(selected, channel)
	}
	return selected
}

// TestAllChannels enqueues a channel_test system task instead of running the
// test loop inline. If any channel_test task is already active, the manual run is
// rejected so the caller does not mistake a scheduled run for this manual one.
func TestAllChannels(c *gin.Context) {
	task, created, err := service.EnqueueSystemTask(model.SystemTaskTypeChannelTest, channelTestTaskPayload{
		Mode:   operation_setting.ChannelTestModeScheduledAll,
		Notify: true,
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !created {
		msg := common.NewMessage("A channel test task is already running or queued. Cannot start this manual task")
		common.ApiErrorStatus(c, http.StatusConflict, msg, gin.H{"data": gin.H{
			"task_id": task.TaskID,
			"status":  task.Status,
			"type":    task.Type,
		}})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"task_id": task.TaskID,
			"status":  task.Status,
		},
	})
}
