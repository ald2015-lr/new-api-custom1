package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

type openAIMessageOutput struct {
	Content          json.RawMessage `json:"content"`
	ReasoningContent json.RawMessage `json:"reasoning_content"`
	Reasoning        json.RawMessage `json:"reasoning"`
	ReasoningDetails json.RawMessage `json:"reasoning_details"`
	Refusal          json.RawMessage `json:"refusal"`
	ToolCalls        json.RawMessage `json:"tool_calls"`
	FunctionCall     json.RawMessage `json:"function_call"`
	Audio            json.RawMessage `json:"audio"`
	Annotations      json.RawMessage `json:"annotations"`
	Images           json.RawMessage `json:"images"`
}

// Keep raw content because compatible Chat providers may use an array of parts.
type chatStreamFrame struct {
	Choices []struct {
		Index        int                 `json:"index"`
		FinishReason *string             `json:"finish_reason"`
		Text         json.RawMessage     `json:"text"`
		Delta        openAIMessageOutput `json:"delta"`
	} `json:"choices"`
	Error any        `json:"error"`
	Usage *dto.Usage `json:"usage"`
}

func (m *openAIMessageOutput) hasOutput() bool {
	return hasChatContent(m.Content) || hasNonEmptyJSONValue(m.ReasoningContent) ||
		hasNonEmptyJSONValue(m.Reasoning) || hasNonEmptyJSONValue(m.ReasoningDetails) ||
		hasNonEmptyJSONValue(m.Refusal) || hasNonEmptyJSONValue(m.ToolCalls) ||
		hasNonEmptyJSONValue(m.FunctionCall) || hasNonEmptyJSONValue(m.Audio) ||
		hasNonEmptyJSONValue(m.Annotations) || hasNonEmptyJSONValue(m.Images)
}

// A content array may contain only empty text placeholders. Preserve actual
// whitespace tokens and non-text parts even when the upstream reports zero.
func hasChatContent(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return hasNonEmptyJSONValue(raw)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := common.Unmarshal(raw, &parts); err != nil {
		return true
	}
	for _, part := range parts {
		if part.Text != "" || (part.Type != "" && part.Type != "text" && part.Type != "output_text") {
			return true
		}
	}
	return false
}

func hasNonEmptyJSONValue(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) || bytes.Equal(b, []byte(`""`)) {
		return false
	}
	if len(b) >= 2 && ((b[0] == '[' && b[len(b)-1] == ']') || (b[0] == '{' && b[len(b)-1] == '}')) {
		return len(bytes.TrimSpace(b[1:len(b)-1])) > 0
	}
	return true
}

// hasOpenAIStreamOutput reports whether an OpenAI Chat Completions or
// Completions SSE data payload carries generated output rather than role-only,
// empty-content, keepalive, or usage-only metadata.
func hasOpenAIStreamOutput(data string) bool {
	var chunk chatStreamFrame
	if err := common.UnmarshalJsonStr(data, &chunk); err != nil {
		return false
	}
	for _, choice := range chunk.Choices {
		if hasNonEmptyJSONValue(choice.Text) || choice.Delta.hasOutput() {
			return true
		}
	}
	return false
}

// The Chat DTO does not retain every output field, such as audio or legacy completions text.
func chatHasOutput(body []byte) bool {
	var reply struct {
		Choices []struct {
			Text    json.RawMessage     `json:"text"`
			Message openAIMessageOutput `json:"message"`
		} `json:"choices"`
	}
	if err := common.Unmarshal(body, &reply); err != nil {
		return true
	}
	for _, choice := range reply.Choices {
		if hasNonEmptyJSONValue(choice.Text) || choice.Message.hasOutput() {
			return true
		}
	}
	return false
}

// 辅助函数
func HandleStreamFormat(c *gin.Context, info *relaycommon.RelayInfo, data string, forceFormat bool, thinkToContent bool) error {
	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		info.SendResponseCount++
		return sendStreamData(c, info, data, forceFormat, thinkToContent)
	case types.RelayFormatClaude:
		return handleClaudeFormat(c, data, info, nil)
	case types.RelayFormatGemini:
		// The stateful relaykit path owns its chunk counter so multi-hop and
		// direct conversions observe the same stream state semantics.
		return handleGeminiFormat(c, data, info)
	}
	return nil
}

// handleClaudeFormat converts one chunk for a Claude client. finalUsage comes
// with the last chunk only, after which finishClaudeStream ends the message.
func handleClaudeFormat(c *gin.Context, data string, info *relaycommon.RelayInfo, finalUsage *dto.Usage) error {
	state := info.EnsureClaudeConvertInfo()
	if state.Done {
		return nil
	}
	var streamResponse dto.ChatCompletionsStreamResponse
	if err := common.Unmarshal(common.StringToByteSlice(data), &streamResponse); err != nil {
		return err
	}

	// The Chat DTO has no error field. An upstream failure must not turn into
	// a finished message through its finish_reason or a usage-only last chunk:
	// the caller ends the message with the error.
	if info.StreamStatus.ResponseFailed() && (streamResponse.IsFinished() || finalUsage != nil && len(streamResponse.Choices) == 0) {
		return nil
	}
	// Preserve provider-specific normalization (for example cache hits)
	// on a real usage frame. Never turn an estimate into an upstream event.
	if finalUsage != nil && streamResponse.Usage != nil {
		streamResponse.Usage = dto.MergeUsageNonZero(streamResponse.Usage, finalUsage)
	}
	// Count each decoded chunk here, including the buffered final chunk.
	// The converter owns the message lifecycle independently of this count.
	info.IncrSendResponseCount()
	result, err := service.ConvertStreamResponse(c, info, types.RelayFormatClaude, &streamResponse)
	if err != nil {
		return err
	}
	claudeResponses, ok := result.Value.([]*dto.ClaudeResponse)
	if !ok {
		return fmt.Errorf("expected Claude stream responses, got %T", result.Value)
	}
	sendClaudeStreamResponses(c, info, claudeResponses)
	return nil
}

func sendClaudeStreamResponses(c *gin.Context, info *relaycommon.RelayInfo, responses []*dto.ClaudeResponse) {
	for _, resp := range responses {
		if resp.Type == "error" {
			info.StreamStatus.MarkFailed(string(types.ErrorCodeBadResponse), "api_error", 0)
		}
		_ = helper.ClaudeData(c, *resp)
	}
}

// finishClaudeStream ends the message of a Claude client that the last chunk
// left open, or that no chunk started, so the client always gets one ending:
// an error event when the upstream failed or was cut, otherwise the
// message_delta and message_stop of a finished answer, whose last chunk need
// not carry a finish_reason. An answer without content still is a message.
func finishClaudeStream(c *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage) {
	state := info.EnsureClaudeConvertInfo()
	if state.Done {
		return
	}
	// A failed answer has a finish reason only when Gemini ended it for a reason
	// of its own (GeminiChatStreamHandler), and then ends like any other.
	if info.StreamStatus.ResponseFailed() && (state.FinishReason == "" || state.FinishReason == "error") {
		state.Done = true
		helper.ReportStreamFailure(c, info, types.NewError(fmt.Errorf("upstream chat stream failed"), types.ErrorCodeBadResponse))
		return
	}
	if helper.ReportStreamInterruption(c, info) {
		state.Done = true
		return
	}
	// Fill gaps with the host estimate without modifying the billing snapshot.
	state.Usage = dto.MergeUsageNonZero(dto.MergeUsageNonZero(nil, usage), state.Usage)
	if !state.MessageStarted {
		finish := constant.FinishReasonStop
		sendClaudeStreamResponses(c, info, relayconvert.StreamResponseOpenAI2Claude(&dto.ChatCompletionsStreamResponse{
			Choices: []dto.ChatCompletionsStreamResponseChoice{{FinishReason: &finish}},
		}, info))
	}
	sendClaudeStreamResponses(c, info, relayconvert.FinalizeStreamResponseOpenAI2Claude(info))
}

func handleGeminiFormat(c *gin.Context, data string, info *relaycommon.RelayInfo) error {
	var streamResponse dto.ChatCompletionsStreamResponse
	if err := common.Unmarshal(common.StringToByteSlice(data), &streamResponse); err != nil {
		logger.LogError(c, common.LogText("failed to unmarshal stream response: %s", err.Error()))
		return err
	}

	state, err := chatToGeminiStreamState(info, &streamResponse)
	if err != nil {
		return err
	}
	results, err := service.ConvertStreamResponseChunk(c, info, state, &streamResponse)
	if err != nil {
		return err
	}
	return sendGeminiStreamResults(c, results)
}

func chatToGeminiStreamState(info *relaycommon.RelayInfo, streamResponse *dto.ChatCompletionsStreamResponse) (*relayconvert.ResponseStreamState, error) {
	if info != nil && info.ChatToGeminiStreamState != nil {
		state, ok := info.ChatToGeminiStreamState.(*relayconvert.ResponseStreamState)
		if !ok || state == nil {
			return nil, fmt.Errorf("invalid Chat-to-Gemini stream state %T", info.ChatToGeminiStreamState)
		}
		return state, nil
	}

	state, err := relayconvert.NewResponseStreamState(types.RelayFormatOpenAI, types.RelayFormatGemini, relayconvert.ResponseStreamOptions{
		ID:      streamResponse.Id,
		Model:   streamResponse.Model,
		Created: streamResponse.Created,
	})
	if err != nil {
		return nil, err
	}
	if info != nil {
		info.ChatToGeminiStreamState = state
	}
	return state, nil
}

func sendGeminiStreamResults(c *gin.Context, results []relayconvert.ResponseResult) error {
	for _, result := range results {
		geminiResponse, ok := result.Value.(*dto.GeminiChatResponse)
		if !ok {
			return fmt.Errorf("expected Gemini stream response, got %T", result.Value)
		}
		if geminiResponse == nil {
			continue
		}
		data, err := common.Marshal(geminiResponse)
		if err != nil {
			logger.LogError(c, common.LogText("failed to marshal gemini response: %s", err.Error()))
			return err
		}
		c.Render(-1, common.CustomEvent{Data: "data: " + string(data)})
		_ = helper.FlushWriter(c)
	}
	return nil
}

func ProcessStreamResponse(streamResponse dto.ChatCompletionsStreamResponse, responseTextBuilder *strings.Builder, toolCount *int) error {
	for _, choice := range streamResponse.Choices {
		responseTextBuilder.WriteString(choice.Delta.GetContentString())
		responseTextBuilder.WriteString(choice.Delta.GetReasoningContent())
		if choice.Delta.ToolCalls != nil {
			if len(choice.Delta.ToolCalls) > *toolCount {
				*toolCount = len(choice.Delta.ToolCalls)
			}
			for _, tool := range choice.Delta.ToolCalls {
				responseTextBuilder.WriteString(tool.Function.Name)
				responseTextBuilder.WriteString(tool.Function.Arguments)
			}
		}
	}
	return nil
}

func processTokenData(info *relaycommon.RelayInfo, data string, responseTextBuilder *strings.Builder, toolCount *int) error {
	relayMode := info.RelayMode
	// Claude and Gemini clients are answered from a chat completions upstream
	// here; their text bills the output when the upstream sends no usage.
	if info.RelayFormat == types.RelayFormatClaude || info.RelayFormat == types.RelayFormatGemini {
		relayMode = relayconstant.RelayModeChatCompletions
	}
	switch relayMode {
	case relayconstant.RelayModeChatCompletions:
		var streamResponse dto.ChatCompletionsStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
			return err
		}
		info.ObserveResponseModel(streamResponse.Model)
		return ProcessStreamResponse(streamResponse, responseTextBuilder, toolCount)
	case relayconstant.RelayModeCompletions:
		var streamResponse dto.CompletionsStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
			return err
		}
		processCompletionsStreamResponse(streamResponse, responseTextBuilder)
	}
	return nil
}

func processCompletionsStreamResponse(streamResponse dto.CompletionsStreamResponse, responseTextBuilder *strings.Builder) {
	for _, choice := range streamResponse.Choices {
		responseTextBuilder.WriteString(choice.Text)
	}
}

func handleLastResponse(lastStreamData string, responseId *string, createAt *int64,
	systemFingerprint *string, model *string, usage **dto.Usage,
	containStreamUsage *bool, info *relaycommon.RelayInfo,
	shouldSendLastResp *bool) error {

	var lastStreamResponse dto.ChatCompletionsStreamResponse
	if err := common.Unmarshal(common.StringToByteSlice(lastStreamData), &lastStreamResponse); err != nil {
		return err
	}

	*responseId = lastStreamResponse.Id
	*createAt = lastStreamResponse.Created
	*systemFingerprint = lastStreamResponse.GetSystemFingerprint()
	*model = lastStreamResponse.Model

	if service.ValidUsage(lastStreamResponse.Usage) {
		*containStreamUsage = true
		*usage = dto.MergeUsageNonZero(*usage, lastStreamResponse.Usage)
		if !info.ShouldIncludeUsage {
			// Only a usage-only chunk is left out. A chunk with choices can
			// carry the last tool call arguments or the finish_reason, and is
			// sent without its usage.
			*shouldSendLastResp = len(lastStreamResponse.Choices) > 0
		}
	}

	return nil
}

func HandleFinalResponse(c *gin.Context, info *relaycommon.RelayInfo, lastStreamData string,
	responseId string, createAt int64, model string, systemFingerprint string,
	usage *dto.Usage, containStreamUsage bool) {

	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		if info.ShouldIncludeUsage && !containStreamUsage && !helper.EmptyStreamWaived(c, info) {
			response := helper.GenerateFinalUsageResponse(responseId, createAt, model, *usage)
			response.SetSystemFingerprint(systemFingerprint)
			helper.ObjectData(c, response)
		}
		if !helper.ReportStreamInterruption(c, info) {
			helper.Done(c)
		}

	case types.RelayFormatClaude:
		if lastStreamData != "" {
			if err := handleClaudeFormat(c, lastStreamData, info, usage); err != nil {
				common.SysLog(common.LogText("error converting Claude stream response: %s", err.Error()))
			}
		}
		finishClaudeStream(c, info, usage)

	case types.RelayFormatGemini:
		var streamResponse dto.ChatCompletionsStreamResponse
		if err := common.Unmarshal(common.StringToByteSlice(lastStreamData), &streamResponse); err != nil {
			common.SysLog(common.LogText("error unmarshalling stream response: %s", err.Error()))
			helper.ReportStreamInterruption(c, info)
			return
		}
		if info.StreamStatus.ResponseFailed() {
			// Its finishReason would say that the answer is complete.
			helper.ReportStreamFailure(c, info, types.NewError(fmt.Errorf("upstream chat stream failed"), types.ErrorCodeBadResponse))
			return
		}

		state, err := chatToGeminiStreamState(info, &streamResponse)
		if err != nil {
			common.SysLog(common.LogText("error creating Gemini stream state: %s", err.Error()))
			return
		}
		state.SetUsage(usage)

		results, err := service.ConvertStreamResponseChunk(c, info, state, &streamResponse)
		if err != nil {
			common.SysLog(common.LogText("error converting final Gemini stream response: %s", err.Error()))
			return
		}
		if err := sendGeminiStreamResults(c, results); err != nil {
			common.SysLog(common.LogText("error sending final Gemini stream response: %s", err.Error()))
			return
		}
		// Finalizing a cut stream would close it with a finishReason the
		// upstream never sent.
		if helper.ReportStreamInterruption(c, info) {
			return
		}

		results, err = service.FinalizeStreamResponse(c, info, state)
		if err != nil {
			common.SysLog(common.LogText("error finalizing Gemini stream response: %s", err.Error()))
			return
		}
		if err := sendGeminiStreamResults(c, results); err != nil {
			common.SysLog(common.LogText("error sending finalized Gemini stream response: %s", err.Error()))
		}
	}
}
