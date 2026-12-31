package perfmetrics

import (
	"context"
	"errors"
	"slices"
	"strings"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailure Outcome = "failure"
	OutcomeIgnored Outcome = "ignored"
)

// ClassifyRelayOutcome decides whether one finished relay counts as a health
// sample, and which. The rule is lenient: whatever the upstream answered is a
// success (a stream that delivered data however it ended, any terminal or
// incomplete answer, a content refusal, a rejection of the request such as a
// 400), and only no answer (a connection failure, a timeout before any data)
// or an answer that blames the upstream (credentials, quota, rate limit, 5xx,
// a missing model, an unusable body) is a failure. Slowness alone is never a
// failure. The site's own rejections and client cancellations are not
// samples; a stream already completed normally without errors remains
// eligible after its context is canceled, and so does an error-free
// non-stream response, since a proxy may close the connection right after it
// is written. Classification is independent of retries, channel disabling and
// billing.
func ClassifyRelayOutcome(ctx context.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) Outcome {
	if info == nil {
		return OutcomeIgnored
	}
	if apiErr != nil && isLocalRejection(rootAPIError(apiErr)) {
		return OutcomeIgnored
	}
	stream := info.StreamStatus.OutcomeSnapshot()
	completedNormally := apiErr == nil
	if info.StreamStatus != nil {
		completedNormally = completedNormally &&
			stream.Response == relaycommon.ResponseOutcomeCompleted &&
			(stream.EndReason == relaycommon.StreamEndReasonEOF || stream.EndReason == relaycommon.StreamEndReasonDone) &&
			!stream.HasErrors && info.StreamStatus.EndError == nil
	}
	if ctx != nil && ctx.Err() == context.Canceled && !completedNormally {
		return OutcomeIgnored
	}
	if apiErr != nil && errors.Is(apiErr, context.Canceled) {
		return OutcomeIgnored
	}
	// A retry that found no channel says nothing about the upstream: the
	// sample is the answer of the attempt before it, without its stream
	// facts (the stream status belongs to the attempt that found none).
	if apiErr != nil && isChannelSelectionFailure(apiErr) {
		if info.LastError == nil || isChannelSelectionFailure(info.LastError) {
			return OutcomeIgnored
		}
		return classifyAPIError(info.LastError)
	}
	if info.PerformanceBusinessRejection {
		return OutcomeSuccess
	}
	// A data event of the upstream: the stream was answered.
	answered := info.HasSendResponse() || info.ReceivedResponseCount > 0
	if stream.Response == relaycommon.ResponseOutcomeFailed {
		// Cut by the upstream before its terminal event, or stopped by the
		// gateway's own error: an answer if data had arrived. The error type
		// cannot tell the gateway's own errors: an upstream that is another
		// new-api sends its errors as new_api_error too.
		if stream.ErrorCode == relaycommon.StreamInterruptedErrorCode || stream.GatewayFailure {
			if answered {
				return OutcomeSuccess
			}
			return OutcomeFailure
		}
		// An error event the upstream sent is judged as its HTTP answer is.
		return classifyAnswer(stream.ErrorCode, stream.ErrorType, stream.ErrorStatus, "")
	}
	if apiErr != nil {
		if info.StreamStatus != nil && answered {
			return OutcomeSuccess
		}
		return classifyAPIError(apiErr)
	}
	if info.StreamStatus == nil {
		return OutcomeSuccess
	}
	deadlineExceeded := errors.Is(info.StreamStatus.EndError, context.DeadlineExceeded)
	if stream.Response == relaycommon.ResponseOutcomeCancelled || stream.EndReason == relaycommon.StreamEndReasonPingFail {
		return OutcomeIgnored
	}
	if stream.EndReason == relaycommon.StreamEndReasonClientGone && !deadlineExceeded {
		return OutcomeIgnored
	}
	if stream.Response == relaycommon.ResponseOutcomeCompleted || stream.Response == relaycommon.ResponseOutcomeIncomplete {
		return OutcomeSuccess
	}
	if answered || stream.EndReason == relaycommon.StreamEndReasonDone {
		return OutcomeSuccess
	}
	switch stream.EndReason {
	case relaycommon.StreamEndReasonEOF, relaycommon.StreamEndReasonHandlerStop, relaycommon.StreamEndReasonNone:
		if !stream.ExpectsTerminal && !stream.HasErrors && !deadlineExceeded {
			return OutcomeSuccess
		}
	}
	// No data: the upstream ended, timed out or broke without answering.
	return OutcomeFailure
}

// channelTestLocalCodes are the codes a channel test fails with before it
// sends anything upstream: the channel or its key could not be selected, or
// the request could not be built, priced or converted. Such a failure says
// nothing about the upstream.
var channelTestLocalCodes = []types.ErrorCode{
	types.ErrorCodeGetChannelFailed,
	types.ErrorCodeChannelNoAvailableKey,
	types.ErrorCodeGenRelayInfoFailed,
	types.ErrorCodeJsonMarshalFailed,
	types.ErrorCodeChannelModelMappedError,
	types.ErrorCodeConvertRequestFailed,
	types.ErrorCodeInvalidApiType,
	types.ErrorCodeCountTokenFailed,
	types.ErrorCodeModelPriceError,
	types.ErrorCodeChannelParamOverrideInvalid,
	types.ErrorCodeNovelAIKeyBusy,
	types.ErrorCodeGeminiFreeKeyBusy,
}

// ClassifyChannelTestOutcome decides whether one finished channel test
// counts as a health sample of its model, by the rule of
// ClassifyRelayOutcome: a test that failed before sending its request is not
// one; an upstream's answer, a rejection such as a 400 included, is a
// success, while credential, rate limit, server and connection failures and
// unusable answers are failures. The relay classifies an upstream's answer
// after the channel's status code mapping, so resetStatusCode, when set,
// applies that mapping (to a copy) as the relay does; a connection failure,
// which the relay does not map, keeps its status. The caller leaves out tests
// that never reached the channel and tests stopped by their own context.
func ClassifyChannelTestOutcome(apiErr *types.NewAPIError, resetStatusCode func(*types.NewAPIError)) Outcome {
	if apiErr == nil {
		return OutcomeSuccess
	}
	root := rootAPIError(apiErr)
	if root.GetErrorType() == types.ErrorTypeNewAPIError {
		if slices.Contains(channelTestLocalCodes, root.GetErrorCode()) {
			return OutcomeIgnored
		}
		return classifyAPIError(root)
	}
	status := root.StatusCode
	if resetStatusCode != nil && root.GetErrorCode() != types.ErrorCodeDoRequestFailed {
		mapped := *root
		resetStatusCode(&mapped)
		status = mapped.StatusCode
	}
	return classifyUpstreamError(root, status)
}

// rootAPIError follows host wrappers back to the error that describes what
// actually happened, e.g. an upstream credential error re-wrapped as a local
// invalid request.
func rootAPIError(apiErr *types.NewAPIError) *types.NewAPIError {
	for {
		var inner *types.NewAPIError
		if !errors.As(apiErr.Unwrap(), &inner) || inner == apiErr {
			return apiErr
		}
		apiErr = inner
	}
}

// localRejectionCodes are the gateway's own refusals of a request before
// anything reaches the upstream: the request, the user's quota or the
// site's moderation said no. They say nothing about the upstream.
var localRejectionCodes = []types.ErrorCode{
	types.ErrorCodeInvalidRequest, types.ErrorCodeSensitiveWordsDetected, types.ErrorCodeReadRequestBodyFailed,
	types.ErrorCodeConvertRequestFailed, types.ErrorCodeAccessDenied, types.ErrorCodeBadRequestBody,
	types.ErrorCodeInsufficientUserQuota, types.ErrorCodePreConsumeTokenQuotaFailed, types.ErrorCodePromptBlocked,
	types.ErrorCodeContentModerationFlagged, types.ErrorCodeContentModerationUnavailable, types.ErrorCodeContentModerationUnsupported,
}

func isLocalRejection(root *types.NewAPIError) bool {
	if root.GetErrorType() != types.ErrorTypeNewAPIError {
		return false
	}
	code := strings.ToLower(string(root.GetErrorCode()))
	if types.ErrorCode(code) == types.ErrorCodeCountTokenFailed {
		// Media of the request that cannot be read, not a failure to count.
		return root.StatusCode >= 400 && root.StatusCode < 500
	}
	return strings.HasPrefix(code, "violation_fee.") || slices.Contains(localRejectionCodes, types.ErrorCode(code))
}

// channelSelectionCodes are the errors of a retry that found no channel or
// key left; they only occur after an attempt that failed.
var channelSelectionCodes = []types.ErrorCode{
	types.ErrorCodeGetChannelFailed, types.ErrorCodeChannelNoAvailableKey, "channel_quota_exhausted",
}

func isChannelSelectionFailure(apiErr *types.NewAPIError) bool {
	return slices.Contains(channelSelectionCodes, rootAPIError(apiErr).GetErrorCode())
}

// classifyAPIError judges a relay error without stream facts: the gateway's
// own rejections are not samples, its other failures are failures (an
// upstream answer without content excepted), and an upstream's answer is
// judged by what it says.
func classifyAPIError(apiErr *types.NewAPIError) Outcome {
	root := rootAPIError(apiErr)
	if root.GetErrorType() != types.ErrorTypeNewAPIError || root.GetErrorCode() == types.ErrorCodeEmptyResponse {
		return classifyUpstreamError(root, root.StatusCode)
	}
	if isLocalRejection(root) {
		return OutcomeIgnored
	}
	// Also the local bad_response_status_code of a provider plugin's key
	// exchange or a Volcengine TTS dial: credential and connection failures.
	return OutcomeFailure
}

// classifyUpstreamError judges an upstream's answer that reached the relay as
// an error, with what the relay kept of its body beside the error's text
// (relaycommon.UpstreamAnswer). status is the answer's HTTP status after the
// channel's status code mapping.
func classifyUpstreamError(root *types.NewAPIError, status int) Outcome {
	message := root.Error()
	var kept *relaycommon.UpstreamAnswer
	if errors.As(root.Err, &kept) {
		message += "\n" + kept.Message
	}
	// A 200 without content: an answer when its body was a well-formed one,
	// no answer when it was an error object or empty, as proxies send.
	if root.GetErrorCode() == types.ErrorCodeEmptyResponse {
		if kept != nil && kept.Empty {
			return OutcomeSuccess
		}
		return OutcomeFailure
	}
	return classifyAnswer(string(root.GetErrorCode()), root.ToOpenAIError().Type, status, message)
}

// upstreamFailureCodes name an upstream that cannot serve: credentials,
// permission, quota, rate limit, overload, a server error or a missing
// model. They win over every other part of an answer, because providers
// also report invalid credentials as invalid_request_error.
var upstreamFailureCodes = []string{
	"invalid_api_key", "api_key_invalid", "api_key_expired", "api_key_service_blocked", "invalid_authentication",
	"authentication_error", "unauthenticated", "permission_denied", "permission_error", "access_denied",
	"insufficient_quota", "quota_exceeded", "resource_exhausted", "rate_limit_exceeded", "rate_limit_error",
	"overloaded_error", "server_error", "internal_error", "service_unavailable", "model_not_found",
	"insufficient_user_quota", "pre_consume_token_quota_failed",
}

// upstreamRejectionCodes name an upstream that answered and refused the
// request itself: a successful call.
var upstreamRejectionCodes = []string{
	"context_length_exceeded", "invalid_request", "invalid_request_error", "invalid_argument",
	"sensitive_words_detected", "prompt_blocked", "content_filter", "content_policy_violation", "safety", "recitation",
	// Gemini's finish reasons without a usable answer
	"malformed_function_call", "malformed_response", "unexpected_tool_call", "no_image", "image_other",
}

// genericRejectionCodes are the protocol's broad request error types among
// upstreamRejectionCodes. Providers put them on credential, permission, rate
// limit and server errors too (OpenAI answers a missing or restricted key with
// 401 or 403 invalid_request_error and no code), so they do not outweigh the
// status; the other rejection codes name the refusal itself.
var genericRejectionCodes = []string{"invalid_request", "invalid_request_error", "invalid_argument"}

func isRejectionCode(value string) bool {
	return slices.Contains(upstreamRejectionCodes, value) || strings.HasPrefix(value, "violation_fee.")
}

// credentialMessageMarkers are texts of a dead key or account that some
// providers send with a 400 and a generic type: Gemini's "API key not
// valid" (INVALID_ARGUMENT), xAI's "Incorrect API key provided", Anthropic's
// "Your credit balance is too low" (invalid_request_error, among the
// automatic disable keywords).
var credentialMessageMarkers = []string{"api key not valid", "api key expired", "api_key_invalid", "incorrect api key", "invalid api key"}

// blamesCredentials reports a message that names a dead key or account: one
// of credentialMessageMarkers or the operator's automatic disable keywords.
func blamesCredentials(message string) bool {
	if message == "" {
		return false
	}
	message = strings.ToLower(message)
	for _, marker := range credentialMessageMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	for _, keyword := range operation_setting.AutomaticDisableKeywords {
		keyword = strings.ToLower(strings.TrimSpace(keyword))
		if keyword != "" && strings.Contains(message, keyword) {
			return true
		}
	}
	return false
}

// classifyAnswer judges an upstream's answer by its code, type, HTTP status
// and message: a failure when it blames the upstream (by its code, its
// message, or a status of credentials, payment, permission, timeout, rate
// limit or server error), a success when the upstream refused the request
// itself, a failure for any other status (a bare 404, connection and body
// failures).
func classifyAnswer(code, errorType string, status int, message string) Outcome {
	code, errorType = strings.ToLower(code), strings.ToLower(errorType)
	if slices.Contains(upstreamFailureCodes, code) || slices.Contains(upstreamFailureCodes, errorType) {
		return OutcomeFailure
	}
	if blamesCredentials(message) {
		return OutcomeFailure
	}
	// A refusal the code names itself (a too-long context, a content filter,
	// a violation fee) is an answer whatever status carries it, e.g. a
	// context limit some upstreams return as 500.
	if isRejectionCode(code) && !slices.Contains(genericRejectionCodes, code) {
		return OutcomeSuccess
	}
	switch {
	case status == 401, status == 402, status == 403, status == 408, status == 429, status >= 500:
		return OutcomeFailure
	}
	if isRejectionCode(code) || isRejectionCode(errorType) {
		return OutcomeSuccess
	}
	switch status {
	case 400, 405, 409, 413, 415, 422:
		return OutcomeSuccess
	}
	return OutcomeFailure
}
