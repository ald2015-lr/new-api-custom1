package openai

import (
	"fmt"
	"io"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

// Only a fully decoded response can establish a terminal status. A response
// may carry both a cancellation status and a typed upstream error.
func decodeResponsesResponse(info *relaycommon.RelayInfo, statusCode int, body []byte) (*dto.OpenAIResponsesResponse, *types.NewAPIError) {
	var response dto.OpenAIResponsesResponse
	if err := common.Unmarshal(body, &response); err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	if upstream := response.GetOpenAIError(); upstream != nil && upstream.Type != "" {
		return &response, types.WithOpenAIError(*upstream, statusCode)
	}
	service.ObserveResponsesJSON(info, &response, body)
	return &response, nil
}

func OaiResponsesHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	// read response body
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	responsesResponse, apiErr := decodeResponsesResponse(info, resp.StatusCode, responseBody)
	if apiErr != nil {
		return nil, apiErr
	}
	NoteResponsesContentFilter(c, responsesResponse)
	info.ObserveResponsesClientTools(responsesResponse.Output...)
	responseBody = rewriteSGLangResponsesCreatedAt(info, responseBody, "created_at", responsesResponse.CreatedAt)

	// 写入新的 response body
	service.IOCopyBytesGracefully(c, resp, responseBody)

	return info.Generation.Usage, nil
}

func OaiResponsesStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, common.LogText("invalid response or response body"))
		return nil, types.NewError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse)
	}

	defer service.CloseResponseBodyGracefully(resp)

	accumulator := service.NewResponsesUsageAccumulator(info)
	var refused *types.NewAPIError

	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {

		// 检查当前数据是否包含 completed 状态和 usage 信息
		streamResponse, err := accumulator.Decode(data)
		if err != nil {
			logger.LogError(c, common.LogText("failed to unmarshal stream response: %s", err.Error()))
			sr.Error(err)
			return
		}
		if streamResponse.Response != nil {
			data = string(rewriteSGLangResponsesCreatedAt(info, []byte(data), "response.created_at", streamResponse.Response.CreatedAt))
		}
		if streamResponse.IsFailure() && !c.Writer.Written() && (streamResponse.Response == nil || streamResponse.Response.Usage == nil) {
			// The client got nothing, and the upstream counted nothing: the
			// attempt fails as a whole and another channel may answer.
			refused = responsesStreamAPIError(streamResponse)
			sr.Stop(refused)
			return
		}
		info.ObserveResponsesEventClientTools(streamResponse)
		NoteResponsesContentFilter(c, streamResponse.Response)
		data = string(MaskResponsesQuotaError(c, streamResponse, []byte(data)))
		if err := helper.ResponseChunkData(c, *streamResponse, data); err != nil {
			sr.Stop(err)
			return
		}
		if (streamResponse.Type == "response.completed" || streamResponse.Type == "response.done") &&
			streamResponse.Response != nil && info.StreamStatus.ResponseOutcome() == string(relaycommon.ResponseOutcomeCompleted) {
			sr.Done()
		}
	})

	if refused != nil {
		return nil, refused
	}
	common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, info.StreamStatus)
	info.StreamStatus.RequireTerminal()
	// Settled before a cut is reported, so the failure it records leaves the
	// partial output billed as before.
	usage := accumulator.Finish()
	helper.ReportStreamInterruption(c, info)
	return usage, nil
}

// MaskResponsesQuotaError puts the channel's message and code in place of an
// upstream balance error in a failure event that goes out as the upstream sent
// it, over SSE or WebSocket, on a channel that hides those. Every other event
// and field stays.
func MaskResponsesQuotaError(c *gin.Context, event *dto.ResponsesStreamResponse, data []byte) []byte {
	if !event.IsFailure() {
		return data
	}
	// The error is an object, of the response or of the event, or the event
	// itself.
	prefix := ""
	for _, path := range []string{"response.error", "error"} {
		if ojson.GetBytes(data, path).IsObject() {
			prefix = path + "."
			break
		}
	}
	detail := types.OpenAIError{
		Type:    ojson.GetBytes(data, prefix+"type").String(),
		Message: ojson.GetBytes(data, prefix+"message").String(),
		Code:    ojson.GetBytes(data, prefix+"code").String(),
	}
	masked := service.MaskUpstreamQuotaError(c, types.WithOpenAIError(detail, http.StatusInternalServerError))
	if masked == nil {
		return data
	}
	fields := map[string]any{
		prefix + "message": common.MessageWithRequestId(masked.Error(), c.GetString(common.RequestIdKey)),
		prefix + "code":    masked.GetErrorCode(),
	}
	if prefix != "" && detail.Type != "" {
		fields[prefix+"type"] = masked.GetErrorType()
	}
	if ojson.GetBytes(data, "status").Exists() {
		fields["status"] = masked.StatusCode
	}
	for path, value := range fields {
		patched, err := ojson.SetBytes(data, path, value)
		if err != nil {
			continue
		}
		data = patched
	}
	return data
}

func rewriteSGLangResponsesCreatedAt(info *relaycommon.RelayInfo, payload []byte, path string, createdAt dto.IntValue) []byte {
	if info.GetChannelType() != constant.ChannelTypeSGLang {
		return payload
	}
	if !ojson.GetBytes(payload, path).Exists() {
		return payload
	}
	patched, err := ojson.SetBytes(payload, path, int(createdAt))
	if err != nil {
		return payload
	}
	return patched
}
