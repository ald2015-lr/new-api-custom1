package helper

import (
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

const (
	streamErrorSentKey       = "stream_error_sent"
	streamInterruptedCode    = relaycommon.StreamInterruptedErrorCode
	streamInterruptedMessage = "upstream stream ended before the response was complete"
)

// WriteStreamError delivers a relay error to a client whose SSE response has
// already started. The status line is gone by then, so the error travels as
// an event in the dialect the client speaks and the stream is terminated.
// Writing a JSON body at that point would glue a non-SSE object onto the
// stream, which every strict client reports as a parse error mid-answer.
// A stream ends once: after a handler reported its failure, an error returned
// for the refund adds no second event.
func WriteStreamError(c *gin.Context, relayFormat types.RelayFormat, apiErr *types.NewAPIError, upstreamURLs ...string) {
	if c == nil || c.Writer == nil || apiErr == nil || c.GetBool(streamErrorSentKey) {
		return
	}
	c.Set(streamErrorSentKey, true)
	switch relayFormat {
	case types.RelayFormatClaude:
		payload, err := common.Marshal(gin.H{"type": "error", "error": apiErr.ToClaudeError(upstreamURLs...)})
		if err != nil {
			return
		}
		_ = ClaudeChunkData(c, dto.ClaudeResponse{Type: "error"}, string(payload))
	case types.RelayFormatOpenAIResponses, types.RelayFormatOpenAIResponsesCompaction:
		openaiErr := apiErr.ToOpenAIError(upstreamURLs...)
		payload, err := common.Marshal(gin.H{
			"type":    "error",
			"code":    openaiErr.Code,
			"message": openaiErr.Message,
			"param":   openaiErr.Param,
		})
		if err != nil {
			return
		}
		_ = ResponseChunkData(c, dto.ResponsesStreamResponse{Type: "error"}, string(payload))
	case types.RelayFormatOpenAIImage:
		// OpenAI's image streams end with an error event, typed like their
		// other events, and send no [DONE].
		payload, err := common.Marshal(gin.H{"type": "error", "error": apiErr.ToOpenAIError(upstreamURLs...)})
		if err != nil {
			return
		}
		_ = ResponseChunkData(c, dto.ResponsesStreamResponse{Type: "error"}, string(payload))
	case types.RelayFormatGemini:
		// The envelope Google APIs use for errors, status included.
		_ = ObjectData(c, gin.H{"error": gin.H{
			"code":    apiErr.StatusCode,
			"message": apiErr.MaskSensitiveError(upstreamURLs...),
			"status":  googleRPCStatus(apiErr.StatusCode),
		}})
	default:
		// Chat completions and every other data:-only stream. openai
		// compatible SDKs raise a typed error for a {"error": ...} chunk.
		_ = ObjectData(c, gin.H{"error": apiErr.ToOpenAIError(upstreamURLs...)})
		Done(c)
	}
}

// ReportStreamFailure tells the client that its stream failed after output had
// reached it. The handler bills that output and returns no error, so the event
// is prepared here as the relay prepares the error of a failed request: an
// upstream balance error that the channel hides goes out, and into the usage
// log, as the channel's message, and the request id is part of the message.
// The stream status already holds the outcome: a failure, or a cancellation,
// which is not held against the channel.
func ReportStreamFailure(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	shown := service.MaskUpstreamQuotaError(c, apiErr)
	if shown != nil {
		logger.LogInfo(c, common.LogText("upstream balance error hidden behind the message of channel #%d", c.GetInt("channel_id")))
		info.StreamStatus.ReplaceErrors(shown.Error())
	} else {
		// A copy: the stream status keeps the error as the upstream sent it.
		clientErr := *apiErr.ForClient()
		shown = &clientErr
	}
	shown.SetMessage(common.MessageWithRequestId(shown.Error(), c.GetString(common.RequestIdKey)))
	common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, info.StreamStatus)
	WriteStreamError(c, info.RelayFormat, shown, common.UpstreamAddresses(c)...)
}

// EmptyStreamWaived reports a text stream that the upstream ended without one
// event, on a channel that does not charge for those, while the client got
// nothing yet. relay.WaiveEmptyStreamFailure turns it into an error next,
// which is refunded and can move to another channel, so the handler writes no
// ending of its own.
func EmptyStreamWaived(c *gin.Context, info *relaycommon.RelayInfo) bool {
	return info.ChannelMeta != nil && info.ChannelSetting.NoChargeEmptyFailure &&
		info.RelayFormat != types.RelayFormatOpenAIImage && info.RelayFormat != relayconstant.RelayFormatNovelAI &&
		info.StreamStatus.EndedWithoutEvent() && !c.Writer.Written()
}

// ReportStreamInterruption ends a stream that the upstream cut before its
// terminal event with an error event in the client's dialect, so the client
// does not take the partial answer for a complete one, and records the stream
// as failed. Billing is untouched: callers settle the partial output as they
// did before. For every other stream, including one whose client is gone, it
// writes nothing and reports false. Callers call it where their terminator
// goes and write the terminator only on false; the chat completions error
// event already ends with [DONE]. It also reports true, with nothing written,
// for a stream that EmptyStreamWaived leaves to the relay.
func ReportStreamInterruption(c *gin.Context, info *relaycommon.RelayInfo) bool {
	if c == nil || info == nil {
		return false
	}
	if EmptyStreamWaived(c, info) {
		return true
	}
	if !info.StreamStatus.Interrupted() || requestContextDone(c) {
		return false
	}
	info.StreamStatus.MarkFailed(streamInterruptedCode, string(types.ErrorTypeUpstreamError), http.StatusBadGateway)
	// As for any stream error, the request must not count as a success
	// against the model request rate limit.
	common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, info.StreamStatus)
	logger.LogError(c, common.LogText("stream interrupted: upstream ended before completion (%s)", info.StreamStatus.Summary()))
	message := common.MessageWithRequestId(streamInterruptedMessage, c.GetString(common.RequestIdKey))
	apiErr := types.WithOpenAIError(types.OpenAIError{
		Message: message,
		Type:    string(types.ErrorTypeUpstreamError),
		Code:    streamInterruptedCode,
	}, http.StatusBadGateway)
	if info.RelayFormat == types.RelayFormatClaude {
		// Anthropic's type for an unexpected server-side failure.
		apiErr = types.WithClaudeError(types.ClaudeError{Type: "api_error", Message: message}, http.StatusBadGateway)
	}
	WriteStreamError(c, info.RelayFormat, apiErr)
	return true
}

// googleRPCStatus is the google.rpc.Code name Google APIs pair with an HTTP
// status in their error envelope.
func googleRPCStatus(httpStatus int) string {
	switch httpStatus {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	}
	switch {
	case httpStatus >= http.StatusInternalServerError:
		return "INTERNAL"
	case httpStatus >= http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	}
	return "UNKNOWN"
}
