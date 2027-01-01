package openai

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel/openrouter"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/tokenkit"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

func sendStreamData(c *gin.Context, info *relaycommon.RelayInfo, data string, forceFormat bool, thinkToContent bool) error {
	if data == "" {
		return nil
	}

	if !forceFormat && !thinkToContent {
		return helper.StringData(c, data)
	}

	var lastStreamResponse dto.ChatCompletionsStreamResponse
	if err := common.UnmarshalJsonStr(data, &lastStreamResponse); err != nil {
		return err
	}

	if !thinkToContent {
		return helper.ObjectData(c, lastStreamResponse)
	}

	// Rewrite reasoning_content into <think> tags inside content. The tag
	// state lives on the request so the block is opened once, closed when
	// answer text starts, and re-opened if the model thinks again later
	// (interleaved thinking); a delta carrying both fields keeps both.
	state := &info.ThinkingContentInfo
	for i := range lastStreamResponse.Choices {
		delta := &lastStreamResponse.Choices[i].Delta
		reasoning := delta.GetReasoningContent()
		text := delta.GetContentString()
		var out strings.Builder
		if reasoning != "" {
			if !state.HasSentThinkingContent {
				out.WriteString("<think>\n")
			} else if state.SendLastThinkingContent {
				out.WriteString("\n<think>\n")
			}
			state.HasSentThinkingContent = true
			state.IsFirstThinkingContent = false
			state.SendLastThinkingContent = false
			out.WriteString(reasoning)
		}
		if text != "" {
			if state.HasSentThinkingContent && !state.SendLastThinkingContent {
				out.WriteString("\n</think>\n")
				state.SendLastThinkingContent = true
			}
			out.WriteString(text)
		}
		if reasoning != "" || text != "" {
			delta.SetContentString(out.String())
		}
		delta.ReasoningContent = nil
		delta.Reasoning = nil
	}

	return helper.ObjectData(c, lastStreamResponse)
}

func OaiStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, common.LogText("invalid response or response body"))
		return nil, types.NewOpenAIError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}

	defer service.CloseResponseBodyGracefully(resp)

	model := info.UpstreamModelName
	var responseId string
	var createAt int64 = 0
	var systemFingerprint string
	var containStreamUsage bool
	var responseTextBuilder strings.Builder
	var toolCount int
	var usage = &dto.Usage{}
	var lastStreamData string
	var secondLastStreamData string // 保留倒数第二个stream data；部分兼容网关把完整usage放在倒数第二个事件
	// pendingStreamData is an event the client has not got yet. A Claude or
	// Gemini client gets each event when the next one arrives, because
	// HandleFinalResponse converts the last one. An OpenAI client gets each
	// event as soon as it arrives; only a usage-only event waits, and it is
	// sent only to a client that asked for usage.
	var pendingStreamData string
	// upstreamErr is the error event the upstream put into the stream. Once the
	// client was told (failureReported), later events are read only to bill.
	var upstreamErr *types.NewAPIError
	failureReported := false

	scanChatStream(c, resp, info, func(data string, sr *helper.StreamResult) {
		if upstreamErr == nil && info.StreamStatus.ResponseFailed() {
			if upstreamErr = chatStreamError(data); upstreamErr != nil && !c.Writer.Written() {
				// Nothing reached the client: the attempt fails as a whole, so
				// it is refunded and another channel may answer.
				sr.Stop(upstreamErr)
				return
			}
		}
		if pendingStreamData != "" && !failureReported && (info.RelayFormat != types.RelayFormatOpenAI || info.ShouldIncludeUsage) {
			if err := HandleStreamFormat(c, info, pendingStreamData, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent); err != nil {
				common.SysLog(common.LogText("error handling stream format: %s", err.Error()))
				sr.Error(err)
			}
		}
		pendingStreamData = ""
		// An OpenAI client gets the upstream's own error event, unless the
		// event would be rebuilt without its error or must stay hidden.
		if upstreamErr != nil && !failureReported &&
			(info.RelayFormat != types.RelayFormatOpenAI || info.ChannelSetting.ForceFormat || info.ChannelSetting.ThinkingToContent ||
				service.MaskUpstreamQuotaError(c, upstreamErr) != nil) {
			helper.ReportStreamFailure(c, info, upstreamErr)
			failureReported = true
		}
		if len(data) > 0 {
			if lastStreamData != "" {
				secondLastStreamData = lastStreamData
			}

			lastStreamData = data
			tokenErr := processTokenData(info, data, &responseTextBuilder, &toolCount)
			if tokenErr != nil {
				logger.LogError(c, common.LogText("error processing stream token data: %s", tokenErr.Error()))
				sr.Error(tokenErr)
			}
			if failureReported {
				return
			}

			if info.RelayFormat != types.RelayFormatOpenAI {
				// A chunk that did not decode is recorded once, above; its
				// conversion would fail on the same decode.
				if tokenErr == nil {
					pendingStreamData = data
				}
				return
			}
			var chunk dto.ChatCompletionsStreamResponse
			if err := common.UnmarshalJsonStr(data, &chunk); err == nil && chunk.Usage != nil {
				if len(chunk.Choices) == 0 && service.ValidUsage(chunk.Usage) {
					pendingStreamData = data
					return
				}
				// The upstream is asked for usage to bill the request; a
				// client that did not ask for it gets the chunk without it.
				if !info.ShouldIncludeUsage {
					if withoutUsage, err := ojson.Delete(data, "usage"); err == nil {
						data = withoutUsage
					}
				}
			}
			if err := HandleStreamFormat(c, info, data, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent); err != nil {
				common.SysLog(common.LogText("error handling stream format: %s", err.Error()))
				sr.Error(err)
			}
		}
	})
	if upstreamErr != nil && !c.Writer.Written() {
		return nil, upstreamErr
	}

	// 处理最后的响应
	shouldSendLastResp := true
	if err := handleLastResponse(lastStreamData, &responseId, &createAt, &systemFingerprint, &model, &usage,
		&containStreamUsage, info, &shouldSendLastResp); err != nil {
		logger.LogError(c, common.LogText("error handling last response: %s, lastStreamData: [%s]", err.Error(), lastStreamData))
	}

	// 部分兼容网关把完整的累计usage附在倒数第二个事件上，随后发送一个空的最后事件。
	// 仅当最后一个事件没有有效usage时，回退到倒数第二个事件的完整快照。
	usageFrame := lastStreamData
	if !containStreamUsage && secondLastStreamData != "" {
		var streamResp struct {
			Usage *dto.Usage `json:"usage"`
		}
		err := common.Unmarshal([]byte(secondLastStreamData), &streamResp)
		if err == nil && streamResp.Usage != nil &&
			streamResp.Usage.PromptTokens > 0 &&
			(streamResp.Usage.CompletionTokens > 0 || streamResp.Usage.TotalTokens > 0) {
			usage = dto.MergeUsageNonZero(usage, streamResp.Usage)
			containStreamUsage = true
			usageFrame = secondLastStreamData

			if common.DebugEnabled {
				logger.LogDebug(c, "usage extracted from second last SSE: PromptTokens=%d, CompletionTokens=%d, TotalTokens=%d, InputTokens=%d, OutputTokens=%d",
					usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens,
					usage.InputTokens, usage.OutputTokens)
			}
		}
	}

	if info.RelayFormat == types.RelayFormatOpenAI {
		// Every other event has been sent; a usage-only last event waited
		// for this decision.
		if shouldSendLastResp && pendingStreamData != "" {
			_ = sendStreamData(c, info, pendingStreamData, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent)
		}
	}

	if !containStreamUsage {
		usage = service.ResponseText2Usage(c, responseTextBuilder.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		usage.CompletionTokens += toolCount * 7
	} else {
		if usage.PromptTokens == 0 && usage.CompletionTokens > 0 {
			// Some forwarders report only completion tokens. The prompt was still
			// sent, so it is filled from the request estimate, as OpenaiHandler does
			// for a non-stream response; the relayed usage chunk stays as received.
			usage.PromptTokens = info.GetEstimatePromptTokens()
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
		service.EstimateForwardedOutput(info, info.Generation.Usage, responseTextBuilder.String)
	}

	applyUsagePostProcessing(info, usage, common.StringToByteSlice(usageFrame))

	if !failureReported {
		HandleFinalResponse(c, info, lastStreamData, responseId, createAt, model, systemFingerprint, usage, containStreamUsage)
	}

	return usage, nil
}

// chatStreamError reads the error event an upstream sends in place of a chat
// chunk, and returns nil for any other event.
func chatStreamError(data string) *types.NewAPIError {
	var frame struct {
		Error any `json:"error"`
	}
	if err := common.UnmarshalJsonStr(data, &frame); err != nil {
		return nil
	}
	detail := dto.GetOpenAIError(frame.Error)
	if detail == nil || detail.Message == "" {
		return nil
	}
	return upstreamStreamError(fmt.Errorf("chat stream error"), *detail)
}

// noteRejectedFinish records for the usage log a finish reason that says a
// safety check withheld or cut the answer: OpenAI's content_filter, Claude's
// refusal, which some relays pass on in this format, and Zhipu's sensitive.
func noteRejectedFinish(c *gin.Context, finishReason string) {
	switch finishReason {
	case constant.FinishReasonContentFilter, "refusal", "sensitive":
		common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "openai_finish_reason="+finishReason)
	}
}

// NoteResponsesContentFilter is noteRejectedFinish for a Responses answer,
// which names the filter as the reason it is incomplete.
func NoteResponsesContentFilter(c *gin.Context, response *dto.OpenAIResponsesResponse) {
	if response != nil && response.IncompleteDetails != nil && response.IncompleteDetails.Reason == constant.FinishReasonContentFilter {
		noteRejectedFinish(c, constant.FinishReasonContentFilter)
	}
}

// scanChatStream 在任何转换、缓冲或补尾帧之前采集 Chat 上游的原始用量、
// 工具调用和终态。首字时间属于整个请求，不能用于判断本次尝试是否有输出。
func scanChatStream(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo, handle func(string, *helper.StreamResult)) {
	seen := make(map[string]struct{})
	var names []string
	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		observeStreamChoices(c, info, data, seen, &names)
		for _, name := range names {
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, name)
		}
		names = names[:0]
		handle(data, sr)
	}, helper.WithFirstResponsePredicate(hasOpenAIStreamOutput))
	info.StreamStatus.RequireTerminal()
}

func observeChatFinishReason(info *relaycommon.RelayInfo, reason *string) {
	if reason == nil || *reason == "" {
		return
	}
	if *reason == "error" {
		info.StreamStatus.MarkFailed("", "", 0)
		return
	}
	if *reason == constant.FinishReasonContentFilter {
		info.PerformanceBusinessRejection = true
	}
	info.StreamStatus.MarkCompleted()
}

// ObserveChatStreamOutcome reads the original Chat frame before a provider
// rewrites it. Adaptors with their own token accounting can ignore the frame.
func ObserveChatStreamOutcome(info *relaycommon.RelayInfo, data string) *chatStreamFrame {
	var frame chatStreamFrame
	if err := common.UnmarshalJsonStr(data, &frame); err != nil {
		return nil
	}
	for _, choice := range frame.Choices {
		info.Generation.HasOutput = info.Generation.HasOutput || hasNonEmptyJSONValue(choice.Text) || choice.Delta.hasOutput()
		observeChatFinishReason(info, choice.FinishReason)
	}
	if upstream := dto.GetOpenAIError(frame.Error); upstream != nil && upstream.Message != "" {
		info.StreamStatus.MarkFailed("", upstream.Type, 0)
	}
	info.Generation.HasOutput = info.Generation.HasOutput || service.UsageHasOutputTokens(frame.Usage)
	return &frame
}

// observeStreamChoices keeps even partial usage frames. The final chunk may
// contain only a finish reason, or omit counts reported earlier. names takes
// the tool calls that start in the chunk, and the usage log the finish reason
// of an answer that a safety check withheld.
func observeStreamChoices(c *gin.Context, info *relaycommon.RelayInfo, data string, seen map[string]struct{}, names *[]string) {
	streamResponse := ObserveChatStreamOutcome(info, data)
	if streamResponse == nil {
		return
	}
	if u := streamResponse.Usage; u != nil {
		service.ObserveChatUsage(info, u, ojson.Get(data, "usage"))
	}
	for _, choice := range streamResponse.Choices {
		var calls []dto.ToolCallResponse
		if len(choice.Delta.ToolCalls) > 0 && common.Unmarshal(choice.Delta.ToolCalls, &calls) == nil {
			*names = append(*names, startedToolCalls(choice.Index, calls, seen)...)
		}
		if choice.FinishReason == nil {
			continue
		}
		noteRejectedFinish(c, *choice.FinishReason)
		if len(seen) == 0 && *choice.FinishReason == constant.FinishReasonFunctionCall {
			// The legacy function_call member is not billed; its finish reason
			// stands for the one call it can hold.
			*names = append(*names, "")
		}
	}
}

// startedToolCalls returns the names of the tool calls that start in one
// choice of a chunk; a call that comes in pieces starts once. seen belongs to
// the whole stream. The name is empty for a custom tool, which chat
// completions keeps outside the function member.
func startedToolCalls(choiceIndex int, calls []dto.ToolCallResponse, seen map[string]struct{}) []string {
	var names []string
	for i, tc := range calls {
		name := strings.TrimSpace(tc.Function.Name)
		callID := strings.TrimSpace(tc.ID)
		if name == "" && (tc.Type != dto.CustomType || callID == "") {
			continue
		}
		toolIdx := i
		if tc.Index != nil {
			toolIdx = *tc.Index
		}
		fallbackKey := fmt.Sprintf("index\x00%d\x00%d\x00%s", choiceIndex, toolIdx, name)
		activeKey := fmt.Sprintf("active\x00%d\x00%d\x00%s", choiceIndex, toolIdx, name)
		if callID != "" {
			idKind := "id"
			if name == "" {
				// Apart from the function calls, whose names are billed.
				idKind = "custom"
			}
			idKey := fmt.Sprintf("%s\x00%d\x00%s", idKind, choiceIndex, callID)
			if _, ok := seen[idKey]; ok {
				continue
			}
			seen[idKey] = struct{}{}
			seen[activeKey] = struct{}{}
			if _, delayedID := seen[fallbackKey]; delayedID {
				delete(seen, fallbackKey)
				continue
			}
		} else {
			if _, ok := seen[fallbackKey]; ok {
				continue
			}
			if _, ok := seen[activeKey]; ok {
				continue
			}
			seen[fallbackKey] = struct{}{}
			seen[activeKey] = struct{}{}
		}
		names = append(names, name)
	}
	return names
}

// CountStreamClientTools counts the tool calls that start in a chat chunk for
// the usage log, on a path that does not bill them. seen belongs to the whole
// stream.
func CountStreamClientTools(info *relaycommon.RelayInfo, choices []dto.ChatCompletionsStreamResponseChoice, seen map[string]struct{}) {
	for i := range choices {
		info.AddClientToolCalls(len(startedToolCalls(choices[i].Index, choices[i].Delta.ToolCalls, seen)))
	}
}

// CountClientTools is CountStreamClientTools for a whole chat answer.
func CountClientTools(info *relaycommon.RelayInfo, choices []dto.OpenAITextResponseChoice) {
	for i := range choices {
		info.AddClientToolCalls(len(choices[i].Message.ParseToolCalls()))
	}
}

func decodeChatResponse(c *gin.Context, info *relaycommon.RelayInfo, status int, responseBody []byte, response *dto.OpenAITextResponse) *types.NewAPIError {
	err := common.Unmarshal(responseBody, response)
	if err != nil {
		return types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	if oaiError := response.GetOpenAIError(); oaiError != nil && oaiError.Type != "" {
		return types.WithOpenAIError(*oaiError, status)
	}

	info.ObserveResponseModel(response.Model)
	// Preserve usage before prompt estimation or protocol conversion can replace it.
	service.ObserveChatUsage(info, &response.Usage, ojson.GetBytes(responseBody, "usage"))
	service.EstimateForwardedOutput(info, info.Generation.Usage, func() string {
		var text strings.Builder
		for i := range response.Choices {
			message := &response.Choices[i].Message
			text.WriteString(message.StringContent())
			text.WriteString(message.GetReasoningContent())
		}
		return text.String()
	})
	ObserveChatOutcome(c, info, responseBody, response.Choices, &response.Usage)
	for _, choice := range response.Choices {
		calls := choice.Message.ParseToolCalls()
		for _, tc := range calls {
			if tc.Function.Name == "" {
				// A custom tool has no function name to bill, but the client
				// runs it all the same.
				info.AddClientToolCalls(1)
				continue
			}
			info.CountBillableToolCallOnce(dto.BuildInCallFunctionCall, tc.Function.Name, tc.ID)
		}
		if len(calls) == 0 && choice.FinishReason == constant.FinishReasonFunctionCall {
			info.AddClientToolCalls(1)
		}
	}
	info.ApplyVendorToolUsage(responseBody)
	return nil
}

// ObserveChatOutcome records output and completion before provider-specific
// usage normalization. It never writes a response or decides whether to retry.
func ObserveChatOutcome(c *gin.Context, info *relaycommon.RelayInfo, responseBody []byte, choices []dto.OpenAITextResponseChoice, usage *dto.Usage) {
	info.Generation.JSONUnfinished = true
	info.Generation.HasOutput = service.UsageHasOutputTokens(usage)
	for _, choice := range choices {
		if text, _ := choice.Message.Content.(string); text != "" || choice.Message.GetReasoningContent() != "" {
			info.Generation.HasOutput = true
		}
		if choice.FinishReason != "" && choice.FinishReason != "error" {
			info.Generation.JSONUnfinished = false
		}
		if choice.FinishReason == constant.FinishReasonContentFilter {
			info.PerformanceBusinessRejection = true
		}
		noteRejectedFinish(c, choice.FinishReason)
	}
	if !info.Generation.HasOutput && len(choices) > 0 {
		info.Generation.HasOutput = chatHasOutput(responseBody)
	}
}

func OpenaiHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	var simpleResponse dto.OpenAITextResponse
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	logger.LogDebug(c, "upstream response body: %s", responseBody)
	// Unmarshal to simpleResponse
	if info.ChannelType == constant.ChannelTypeOpenRouter && info.ChannelOtherSettings.IsOpenRouterEnterprise() {
		// 尝试解析为 openrouter enterprise
		var enterpriseResponse openrouter.OpenRouterEnterpriseResponse
		err = common.Unmarshal(responseBody, &enterpriseResponse)
		if err != nil {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
		if enterpriseResponse.Success {
			responseBody = enterpriseResponse.Data
		} else {
			logger.LogError(c, common.LogText("openrouter enterprise response success=false, data: %s", enterpriseResponse.Data))
			return nil, types.NewOpenAIError(fmt.Errorf("openrouter response success=false"), types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
	}

	if info.RelayMode == relayconstant.RelayModeEmbeddings {
		if apiErr := helper.EmbeddingAnswerError(c, info, responseBody); apiErr != nil {
			return nil, apiErr
		}
	}
	if apiErr := decodeChatResponse(c, info, resp.StatusCode, responseBody, &simpleResponse); apiErr != nil {
		return nil, apiErr
	}

	forceFormat := false
	if info.ChannelSetting.ForceFormat {
		forceFormat = true
	}

	usageModified := false
	if simpleResponse.Usage.PromptTokens == 0 {
		completionTokens := simpleResponse.Usage.CompletionTokens
		if completionTokens == 0 {
			for _, choice := range simpleResponse.Choices {
				// An image returned as Markdown base64 counts as one image.
				text, images := service.StripInlineImages(choice.Message.StringContent() + choice.Message.GetReasoningContent())
				completionTokens += tokenkit.Count(info.UpstreamModelName, text) + len(images)*service.InlineImageCompletionTokens
			}
			// The usage log shows output counted here as local, as for a
			// stream; output tokens the upstream reported stay upstream.
			common.SetContextKey(c, constant.ContextKeyLocalCountTokens, true)
		}
		fallbackUsage := &dto.Usage{
			PromptTokens:     info.GetEstimatePromptTokens(),
			CompletionTokens: completionTokens,
			TotalTokens:      info.GetEstimatePromptTokens() + completionTokens,
		}
		simpleResponse.Usage = *fallbackUsage
		usageModified = true
	}

	applyUsagePostProcessing(info, &simpleResponse.Usage, responseBody)

	// builtBody: the client gets a body new-api built (converted, or
	// re-marshalled for force_format), not the upstream's.
	builtBody := false
	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		if usageModified {
			usageJSON, err := common.Marshal(simpleResponse.Usage)
			if err != nil {
				return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
			}
			responseBody, err = ojson.SetRawBytes(responseBody, "usage", usageJSON)
			if err != nil {
				return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
			}
		}
		if forceFormat {
			responseBody, err = common.Marshal(simpleResponse)
			if err != nil {
				return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
			}
			builtBody = true
		} else {
			break
		}
	case types.RelayFormatClaude:
		convertResult, err := service.ConvertResponse(c, info, types.RelayFormatClaude, &simpleResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		claudeRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = claudeRespStr
		builtBody = true
	case types.RelayFormatGemini:
		convertResult, err := service.ConvertResponse(c, info, types.RelayFormatGemini, &simpleResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		geminiRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = geminiRespStr
		builtBody = true
	}

	if builtBody {
		service.IOCopyJSONBytesGracefully(c, resp, responseBody)
	} else {
		service.IOCopyBytesGracefully(c, resp, responseBody)
	}

	return &simpleResponse.Usage, nil
}
