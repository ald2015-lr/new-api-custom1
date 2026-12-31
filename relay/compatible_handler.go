package relay

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/novelai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/samber/lo"

	"github.com/gin-gonic/gin"
)

func TextHelper(c *gin.Context, info *relaycommon.RelayInfo) (newAPIError *types.NewAPIError) {
	info.InitChannelMeta(c)
	// An attempt on a NovelAI channel or on Imagen reserves the images of
	// the chat (service.PrepareChatImageBilling); any other attempt bills
	// the call once again. A request the NovelAI price table reserved
	// before a channel was chosen keeps that reservation: a NovelAI adaptor
	// reserves its images, and another channel settles at the estimate.
	info.BillingImageCount = nil
	if info.ImageRequestCount > 0 {
		if info.ProviderRequestEstimateUSD <= 0 {
			if apiErr := service.PrepareChatImageBilling(c, info, 1); apiErr != nil {
				return apiErr
			}
		}
		info.ImageRequestCount = 0
	}

	textReq, ok := info.Request.(*dto.GeneralOpenAIRequest)
	if !ok {
		return types.NewErrorWithStatusCode(fmt.Errorf("invalid request type, expected dto.GeneralOpenAIRequest, got %T", info.Request), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}

	request, err := common.DeepCopy(textReq)
	if err != nil {
		return types.NewError(fmt.Errorf("failed to copy request to GeneralOpenAIRequest: %w", err), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}

	if request.WebSearchOptions != nil {
		c.Set("chat_completion_web_search_context_size", request.WebSearchOptions.SearchContextSize)
	}

	err = helper.ModelMappedHelper(c, info, request)
	if err != nil {
		return types.NewError(err, types.ErrorCodeChannelModelMappedError, types.ErrOptionWithSkipRetry())
	}
	// A NovelAI model of a token that uses the free allowance only goes to
	// NovelAI channels alone, before anything is billed.
	if apiErr := novelai.FreeOnlyChannelError(c, info); apiErr != nil {
		return apiErr
	}
	if err := helper.ApplyReasoningModelSuffix(c, info, request); err != nil {
		return newConvertRequestFailedError(c, info, err)
	}

	includeUsage := true
	// 判断用户是否需要返回使用情况
	if request.StreamOptions != nil {
		includeUsage = request.StreamOptions.IncludeUsage
	}

	// 如果不支持StreamOptions，将StreamOptions设置为nil
	if !info.SupportStreamOptions || !lo.FromPtrOr(request.Stream, false) {
		request.StreamOptions = nil
	} else {
		// 如果支持StreamOptions，且请求中没有设置StreamOptions，根据配置文件设置StreamOptions
		if constant.ForceStreamOption {
			request.StreamOptions = &dto.StreamOptions{
				IncludeUsage: true,
			}
		}
	}

	info.ShouldIncludeUsage = includeUsage

	adaptor := GetAdaptor(info.ApiType)
	if adaptor == nil {
		return types.NewError(fmt.Errorf("invalid api type: %d", info.ApiType), types.ErrorCodeInvalidApiType, types.ErrOptionWithSkipRetry())
	}
	adaptor.Init(info)

	usePassThrough := info.UsePassThroughBody()
	if info.RelayMode == relayconstant.RelayModeChatCompletions &&
		!usePassThrough &&
		!info.RouteDisablesPassThrough &&
		service.ShouldChatCompletionsUseResponsesGlobal(info.ChannelId, info.ChannelType, info.OriginModelName) {
		applySystemPromptIfNeeded(c, info, request)
		usage, newApiErr := textRequestViaResponses(c, info, adaptor, request)
		if newApiErr != nil {
			return newApiErr
		}

		consumeChatQuota(c, info, usage)
		return nil
	}

	var requestBody io.Reader
	// Imagen answers a chat with generated images (a Vertex channel).
	var imagen outboundImageCounter
	if strings.HasPrefix(info.UpstreamModelName, "imagen") {
		imagen, _ = adaptor.(outboundImageCounter)
	}

	if usePassThrough {
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			return types.NewErrorWithStatusCode(err, types.ErrorCodeReadRequestBodyFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
		}
		if newAPIError = requestplugin.PassThrough(c, info, storage); newAPIError != nil {
			return newAPIError
		}
		if common.DebugEnabled {
			if debugBytes, bErr := storage.Bytes(); bErr == nil {
				logger.LogDebug(c, "requestBody: %s", debugBytes)
			}
		}
		if imagen != nil {
			raw, err := storage.Bytes()
			if err != nil {
				return types.NewErrorWithStatusCode(err, types.ErrorCodeReadRequestBodyFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
			}
			if apiErr := reserveImagenChat(c, info, imagen, raw); apiErr != nil {
				return apiErr
			}
		}
		requestBody = common.NewReplayableBodyReader(storage)
		if info.RelayMode == relayconstant.RelayModeChatCompletions {
			body, closer, apiErr := passthroughChatBody(storage, info)
			if apiErr != nil {
				return apiErr
			}
			if closer != nil {
				defer closer.Close()
			}
			requestBody = body
		}
	} else {
		convertedRequest, err := adaptor.ConvertOpenAIRequest(c, info, request)
		if err != nil {
			return newConvertRequestFailedError(c, info, err)
		}
		relaycommon.AppendRequestConversionFromRequest(info, convertedRequest)

		if req, ok := convertedRequest.(*dto.GeneralOpenAIRequest); ok {
			applySystemPromptIfNeeded(c, info, req)
		}

		jsonData, err := common.Marshal(convertedRequest)
		if err != nil {
			return types.NewError(err, types.ErrorCodeJsonMarshalFailed, types.ErrOptionWithSkipRetry())
		}

		// remove disabled fields for OpenAI API
		jsonData, err = relaycommon.RemoveDisabledFieldsForAttempt(jsonData, info)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}
		if info.RelayMode == relayconstant.RelayModeChatCompletions {
			jsonData, err = relaycommon.ApplyGatewaySafetyIdentifier(jsonData, info)
			if err != nil {
				return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
			}
		}

		built := jsonData
		if jsonData, newAPIError = requestplugin.Outbound(c, info, jsonData); newAPIError != nil {
			return newAPIError
		}
		// apply param override
		if len(info.ParamOverride) > 0 {
			jsonData, err = relaycommon.ApplyParamOverrideWithRelayInfo(jsonData, info)
			if err != nil {
				return newAPIErrorFromParamOverride(err)
			}
		}
		if apiErr := checkNovelAIOverride(info, adaptor, built, jsonData, info.ImageRequestCount); apiErr != nil {
			return apiErr
		}
		if jsonData, newAPIError = finalizeTextRequest(c, info, adaptor, jsonData); newAPIError != nil {
			return newAPIError
		}

		if imagen != nil {
			if apiErr := reserveImagenChat(c, info, imagen, jsonData); apiErr != nil {
				return apiErr
			}
		}

		logger.LogDebug(c, "text request body: %s", jsonData)

		body, closer, err := relaycommon.NewOutboundJSONBody(jsonData)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}
		defer closer.Close()
		jsonData = nil
		requestBody = body
	}

	usage, apiErr := doTextRequest(c, info, adaptor, requestBody)
	if apiErr != nil {
		return apiErr
	}

	// A chat answered with generated images (a NovelAI channel, Imagen) is
	// billed per image, which the log shows as on the image routes.
	var logContent []*common.Message
	if a, ok := adaptor.(consumeLogContentAdaptor); ok {
		logContent = append(logContent, a.ConsumeLogContent()...)
	}
	if info.ImageRequestCount > 0 {
		logContent = append(logContent, common.NewMessage("Image count {{count}}", map[string]any{"count": info.SettledImageCount()}))
	}
	consumeChatQuota(c, info, usage, logContent...)
	return nil
}

// reserveImagenChat reserves the images Imagen generates for a chat, before
// the attempt is sent. The count is the one in body, the body sent upstream,
// which channel overrides and request plugins may have changed.
func reserveImagenChat(c *gin.Context, info *relaycommon.RelayInfo, counter outboundImageCounter, body []byte) *types.NewAPIError {
	n, err := counter.OutboundImageCount(body)
	if err != nil {
		return types.NewErrorWithStatusCode(fmt.Errorf("invalid image billing parameters: %w", err), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	quantityRequest := dto.ImageRequest{N: n}
	count, err := quantityRequest.ImageCount(false)
	if err != nil {
		return types.NewErrorWithStatusCode(err, types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	return service.PrepareChatImageBilling(c, info, count)
}

// passthroughChatBody is the body a passthrough attempt sends to a Chat
// Completions endpoint: the client's stored bytes, except that an OpenAI
// channel with send_safety_identifier on gets the gateway's
// safety_identifier in place of the client's (every other byte stays the
// client's). closer is nil when the body is the storage itself.
func passthroughChatBody(storage common.BodyStorage, info *relaycommon.RelayInfo) (io.Reader, io.Closer, *types.NewAPIError) {
	body := common.NewReplayableBodyReader(storage)
	if !info.ChannelOtherSettings.SendSafetyIdentifier {
		return body, nil, nil
	}
	raw, err := storage.Bytes()
	if err != nil {
		return nil, nil, types.NewErrorWithStatusCode(err, types.ErrorCodeReadRequestBodyFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	identified, err := relaycommon.ApplyGatewaySafetyIdentifier(raw, info)
	if err != nil {
		return nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	if bytes.Equal(identified, raw) {
		return body, nil, nil
	}
	identifiedBody, closer, err := relaycommon.NewOutboundJSONBody(identified)
	if err != nil {
		return nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	return identifiedBody, closer, nil
}

// doTextRequest handles a single upstream attempt for the standard text
// handlers. Only transport and protocol errors participate in retries.
func doTextRequest(c *gin.Context, info *relaycommon.RelayInfo, adaptor channel.Adaptor, body io.Reader) (*dto.Usage, *types.NewAPIError) {
	raw, err := adaptor.DoRequest(c, info, body)
	if err != nil {
		if info.RelayFormat == types.RelayFormatGemini {
			logger.LogError(c, common.LogText("Do gemini request failed: %s", err.Error()))
		}
		return nil, types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
	}
	statusCodeMapping := c.GetString("status_code_mapping")
	// SDK-backed adaptors can handle the request entirely in DoResponse.
	resp, _ := raw.(*http.Response)
	if resp != nil {
		if info.RelayMode != relayconstant.RelayModeResponses && info.RelayMode != relayconstant.RelayModeResponsesCompact {
			info.IsStream = info.IsStream || strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
		}
		if resp.StatusCode != http.StatusOK {
			apiErr := service.RelayErrorHandler(c.Request.Context(), resp, false)
			service.ResetStatusCode(apiErr, statusCodeMapping)
			return nil, apiErr
		}
	}
	result, apiErr := adaptor.DoResponse(c, resp, info)
	if apiErr == nil {
		apiErr = WaiveEmptyStreamFailure(c, info)
	}
	if apiErr != nil {
		service.ResetStatusCode(apiErr, statusCodeMapping)
		return nil, apiErr
	}
	return result.(*dto.Usage), nil
}

// consumeChatQuota 只选择文本或音频计价方式。即使没有输出也要继续结算，
// 由 service.settleUsageQuota 统一决定实际扣款并处理预扣额度。
func consumeChatQuota(c *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage, logContent ...*common.Message) {
	hasAudio := usage.CompletionTokenDetails.AudioTokens > 0 || usage.PromptTokensDetails.AudioTokens > 0
	if hasAudio && (ratio_setting.ContainsAudioRatio(info.OriginModelName) || ratio_setting.ContainsAudioCompletionRatio(info.OriginModelName)) {
		service.PostAudioConsumeQuota(c, info, usage, logContent)
		return
	}
	service.PostTextConsumeQuota(c, info, usage, logContent)
}
