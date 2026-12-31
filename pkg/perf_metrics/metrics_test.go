package perfmetrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClassifyRelayOutcome covers the lenient rule row by row: whatever the
// upstream answered is a success, no answer and answers that blame the
// upstream are failures, the site's own rejections and client cancellations
// are not samples.
func TestClassifyRelayOutcome(t *testing.T) {
	previousKeywords := operation_setting.AutomaticDisableKeywords
	operation_setting.AutomaticDisableKeywords = append(slices.Clone(previousKeywords), "Golden Account Suspended")
	t.Cleanup(func() { operation_setting.AutomaticDisableKeywords = previousKeywords })

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	end := func(reason relaycommon.StreamEndReason, err error) func(*relaycommon.StreamStatus) {
		return func(s *relaycommon.StreamStatus) { s.SetEndReason(reason, err) }
	}
	terminal := func(mark func(*relaycommon.StreamStatus), reason relaycommon.StreamEndReason) func(*relaycommon.StreamStatus) {
		return func(s *relaycommon.StreamStatus) {
			s.RequireTerminal()
			mark(s)
			s.SetEndReason(reason, nil)
		}
	}
	failed := func(code, errorType string, status int) func(*relaycommon.StreamStatus) {
		return terminal(func(s *relaycommon.StreamStatus) { s.MarkFailed(code, errorType, status) }, relaycommon.StreamEndReasonEOF)
	}
	gatewayFailed := func(code, errorType string, status int) func(*relaycommon.StreamStatus) {
		return terminal(func(s *relaycommon.StreamStatus) { s.MarkGatewayFailed(code, errorType, status) }, relaycommon.StreamEndReasonEOF)
	}
	cutShort := func(reason relaycommon.StreamEndReason) func(*relaycommon.StreamStatus) {
		return func(s *relaycommon.StreamStatus) {
			s.RequireTerminal()
			s.SetEndReason(reason, nil)
		}
	}
	upstream := func(message, errorType, code string, status int) *types.NewAPIError {
		return types.WithOpenAIError(types.OpenAIError{Message: message, Type: errorType, Code: code}, status)
	}
	badStatus := func(status int) *types.NewAPIError {
		return types.NewOpenAIError(fmt.Errorf("bad response status code %d, body: <html>error</html>", status), types.ErrorCodeBadResponseStatusCode, status)
	}
	// OpenAI sends a missing or restricted key with code null.
	withoutCode := func(message, errorType string, status int) *types.NewAPIError {
		return types.WithOpenAIError(types.OpenAIError{Message: message, Type: errorType}, status)
	}
	emptyResponse := func(wellFormed bool) *types.NewAPIError {
		err := types.NewOpenAIError(errors.New("empty response from Gemini API"), types.ErrorCodeEmptyResponse, 500)
		if wellFormed {
			relaycommon.MarkEmptyAnswer(err)
		}
		return err
	}
	keptMessage := func(err *types.NewAPIError, message string) *types.NewAPIError {
		relaycommon.KeepUpstreamMessage(err, message)
		return err
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  *types.NewAPIError
		// stream, when set, makes the request a stream and sets its status.
		stream func(*relaycommon.StreamStatus)
		// answered: the upstream sent a first data event.
		answered  bool
		rejection bool
		lastErr   *types.NewAPIError
		want      Outcome
	}{
		// R1: the site's own rejections.
		{name: "local rate limit", err: types.NewErrorWithStatusCode(errors.New("limited"), types.ErrorCodeInvalidRequest, 429), want: OutcomeIgnored},
		{name: "local quota", err: types.NewError(errors.New("quota"), types.ErrorCodeInsufficientUserQuota), want: OutcomeIgnored},
		{name: "local violation fee", err: types.NewError(errors.New("csam"), types.ErrorCodeViolationFeeGrokCSAM), want: OutcomeIgnored},
		{name: "local sensitive words", err: types.NewErrorWithStatusCode(errors.New("words"), types.ErrorCodeSensitiveWordsDetected, 400), want: OutcomeIgnored},
		{name: "moderation flag", err: types.NewErrorWithStatusCode(errors.New("flagged"), types.ErrorCodeContentModerationFlagged, 400), rejection: true, want: OutcomeIgnored},
		{name: "moderation unavailable", err: types.NewErrorWithStatusCode(errors.New("unavailable"), types.ErrorCodeContentModerationUnavailable, 503), want: OutcomeIgnored},
		{name: "moderation unsupported", err: types.NewErrorWithStatusCode(errors.New("unsupported"), types.ErrorCodeContentModerationUnsupported, 400), want: OutcomeIgnored},
		{name: "local client count token failure", err: types.NewError(errors.New("bad base64"), types.ErrorCodeCountTokenFailed, types.ErrOptionWithStatusCode(400)), want: OutcomeIgnored},
		{name: "local internal count token failure", err: types.NewError(errors.New("internal"), types.ErrorCodeCountTokenFailed), want: OutcomeFailure},
		// R2: client cancellations.
		{name: "client cancellation", ctx: canceled, err: types.NewOpenAIError(errors.New("context canceled"), types.ErrorCodeDoRequestFailed, 500), want: OutcomeIgnored},
		{name: "client cancellation while reading a stream", ctx: canceled, stream: cutShort(relaycommon.StreamEndReasonScannerErr), answered: true, want: OutcomeIgnored},
		{name: "connection closed after non-stream response", ctx: canceled, want: OutcomeSuccess},
		{name: "connection closed after a completed stream", ctx: canceled, stream: terminal((*relaycommon.StreamStatus).MarkCompleted, relaycommon.StreamEndReasonDone), answered: true, want: OutcomeSuccess},
		{name: "upstream call canceled", err: types.NewError(fmt.Errorf("do request: %w", context.Canceled), types.ErrorCodeDoRequestFailed), want: OutcomeIgnored},
		// R3: a retry that found no channel is judged by the answer before it.
		{name: "no channel left after an upstream 500", err: types.NewError(errors.New("none"), types.ErrorCodeGetChannelFailed), lastErr: types.InitOpenAIError("unknown", 500), want: OutcomeFailure},
		{name: "no channel left after an upstream 400", err: types.NewError(errors.New("none"), types.ErrorCodeGetChannelFailed), lastErr: upstream("bad", "invalid_request_error", "bad", 400), want: OutcomeSuccess},
		{name: "no channel and no attempt before", err: types.NewErrorWithStatusCode(errors.New("disabled"), types.ErrorCodeGetChannelFailed, 403), want: OutcomeIgnored},
		{name: "no key left after a timeout", err: types.NewErrorWithStatusCode(errors.New("no keys"), types.ErrorCodeChannelNoAvailableKey, 500), lastErr: types.NewOpenAIError(context.DeadlineExceeded, types.ErrorCodeDoRequestFailed, 500), want: OutcomeFailure},
		{name: "channel quota reached without an attempt", err: types.NewErrorWithStatusCode(errors.New("quota"), "channel_quota_exhausted", 429), want: OutcomeIgnored},
		// R4: content refusals flagged by the adaptors.
		{name: "content refusal", rejection: true, want: OutcomeSuccess},
		{name: "streamed content refusal", stream: terminal(func(s *relaycommon.StreamStatus) { s.MarkIncomplete("content_filter") }, relaycommon.StreamEndReasonDone), rejection: true, want: OutcomeSuccess},
		{name: "upstream refusal answered as 400", err: upstream("blocked", "upstream_error", "400", 400), rejection: true, want: OutcomeSuccess},
		// R5a: a stream cut short, or stopped by the gateway's own error.
		{name: "data then EOF, reported as interrupted", stream: failed(relaycommon.StreamInterruptedErrorCode, "upstream_error", 502), answered: true, want: OutcomeSuccess},
		{name: "no data then EOF, reported as interrupted", stream: failed(relaycommon.StreamInterruptedErrorCode, "upstream_error", 502), want: OutcomeFailure},
		{name: "data then the gateway's own stream error", stream: gatewayFailed("bad_response_body", "new_api_error", 500), answered: true, want: OutcomeSuccess},
		{name: "no data then the gateway's own stream error", stream: gatewayFailed("bad_response_body", "new_api_error", 500), want: OutcomeFailure},
		// R5b: an error event the upstream sent, also one of type
		// new_api_error from an upstream that is another new-api.
		{name: "data then an upstream new-api's own error event", stream: failed("new_api_error", "new_api_error", 500), answered: true, want: OutcomeFailure},
		{name: "explicit stream error 503", stream: failed("503", "upstream_error", 503), answered: true, want: OutcomeFailure},
		{name: "explicit stream server error after completion", stream: terminal(func(s *relaycommon.StreamStatus) { s.MarkCompleted(); s.MarkFailed("", "server_error", 0) }, relaycommon.StreamEndReasonEOF), answered: true, want: OutcomeFailure},
		{name: "explicit stream invalid request", stream: failed("golden_invalid", "invalid_request_error", 400), answered: true, want: OutcomeSuccess},
		{name: "explicit stream context limit", stream: failed("context_length_exceeded", "", 0), answered: true, want: OutcomeSuccess},
		// R6a: an error after the stream had data.
		{name: "error after stream data", err: types.NewOpenAIError(errors.New("reset"), types.ErrorCodeBadResponseBody, 500), stream: end(relaycommon.StreamEndReasonScannerErr, errors.New("reset")), answered: true, want: OutcomeSuccess},
		{name: "error before stream data", err: types.NewOpenAIError(errors.New("reset"), types.ErrorCodeBadResponseBody, 500), stream: end(relaycommon.StreamEndReasonScannerErr, errors.New("reset")), want: OutcomeFailure},
		// R6b: the gateway's other failures.
		{name: "local failure", err: types.NewError(errors.New("bad"), types.ErrorCodeGenRelayInfoFailed), want: OutcomeFailure},
		{name: "local key exchange failure with an upstream status", err: types.NewErrorWithStatusCode(errors.New("bad key"), types.ErrorCodeBadResponseStatusCode, 400), want: OutcomeFailure},
		// R6c: upstream answers.
		{name: "upstream 400", err: types.InitOpenAIError("unknown", 400), want: OutcomeSuccess},
		{name: "upstream 400 with an HTML body", err: badStatus(400), want: OutcomeSuccess},
		{name: "upstream invalid request", err: upstream("bad", "invalid_request_error", "golden_invalid", 400), want: OutcomeSuccess},
		{name: "upstream context limit returned as 500", err: types.InitOpenAIError("context_length_exceeded", 500), want: OutcomeSuccess},
		{name: "Gemini invalid argument", err: upstream("Request contains an invalid argument.", "upstream_error", "400", 400), want: OutcomeSuccess},
		{name: "Gemini failed precondition", err: upstream("User location is not supported for the API use.", "upstream_error", "400", 400), want: OutcomeSuccess},
		{name: "upstream violation fee", err: types.InitOpenAIError("violation_fee.grok.csam", 403), want: OutcomeSuccess},
		{name: "upstream 405", err: badStatus(405), want: OutcomeSuccess},
		{name: "upstream 409", err: badStatus(409), want: OutcomeSuccess},
		{name: "upstream 413", err: badStatus(413), want: OutcomeSuccess},
		{name: "upstream 415", err: badStatus(415), want: OutcomeSuccess},
		{name: "upstream 422", err: upstream("bad", "invalid_request_error", "", 422), want: OutcomeSuccess},
		{name: "upstream 404 invalid request", err: upstream("unknown url", "invalid_request_error", "", 404), want: OutcomeSuccess},
		{name: "Gemini answer without candidates", err: emptyResponse(true), want: OutcomeSuccess},
		{name: "200 without candidates that is no answer", err: emptyResponse(false), want: OutcomeFailure},
		{name: "upstream credentials returned as 400", err: types.InitOpenAIError("invalid_api_key", 400), want: OutcomeFailure},
		{name: "credentials code wins over invalid_request_error", err: upstream("bad key", "invalid_request_error", "invalid_api_key", 400), want: OutcomeFailure},
		{name: "wrapped credentials keep their cause", err: types.NewErrorWithStatusCode(types.InitOpenAIError("invalid_api_key", 400), types.ErrorCodeInvalidRequest, 400), want: OutcomeFailure},
		{name: "Anthropic credit balance 400", err: upstream("Your credit balance is too low to access the Anthropic API.", "invalid_request_error", "", 400), want: OutcomeFailure},
		{name: "Gemini API key not valid 400", err: upstream("API key not valid. Please pass a valid API key.", "upstream_error", "400", 400), want: OutcomeFailure},
		{name: "Gemini API key expired 400", err: upstream("API key expired. Please renew the API key.", "upstream_error", "400", 400), want: OutcomeFailure},
		{name: "operator keyword in a 400", err: upstream("golden account suspended", "invalid_request_error", "", 400), want: OutcomeFailure},
		{name: "xAI incorrect API key 400", err: types.NewOpenAIError(errors.New("Incorrect API key provided: xa***yz."), types.ErrorCodeBadResponseStatusCode, 400), want: OutcomeFailure},
		{name: "invalid API key 400", err: upstream("Invalid API key", "upstream_error", "400", 400), want: OutcomeFailure},
		{name: "key message kept beside the error text", err: keptMessage(types.NewOpenAIError(errors.New("bad response status code 400"), types.ErrorCodeBadResponseStatusCode, 400), "API key not valid. Please pass a valid API key."), want: OutcomeFailure},
		{name: "argument message kept beside the error text", err: keptMessage(types.NewOpenAIError(errors.New("bad response status code 400"), types.ErrorCodeBadResponseStatusCode, 400), "Request contains an invalid argument."), want: OutcomeSuccess},
		{name: "upstream 401", err: types.InitOpenAIError("unknown", 401), want: OutcomeFailure},
		{name: "OpenAI missing key 401", err: withoutCode("You didn't provide an API key.", "invalid_request_error", 401), want: OutcomeFailure},
		{name: "OpenAI deactivated account 401", err: upstream("This account is deactivated.", "invalid_request_error", "account_deactivated", 401), want: OutcomeFailure},
		{name: "upstream 402 with invalid_request_error", err: withoutCode("Insufficient credits", "invalid_request_error", 402), want: OutcomeFailure},
		{name: "upstream 403 with invalid_request_error", err: withoutCode("Missing scopes: model.request", "invalid_request_error", 403), want: OutcomeFailure},
		{name: "upstream 429 with invalid_request_error", err: withoutCode("Too many requests", "invalid_request_error", 429), want: OutcomeFailure},
		{name: "upstream 503 with invalid_request_error", err: withoutCode("Service unavailable", "invalid_request_error", 503), want: OutcomeFailure},
		{name: "upstream 401 with invalid_request_error as its code", err: types.InitOpenAIError("invalid_request_error", 401), want: OutcomeFailure},
		{name: "upstream content filter returned as 403", err: upstream("blocked", "invalid_request_error", "content_filter", 403), want: OutcomeSuccess},
		{name: "upstream 403", err: badStatus(403), want: OutcomeFailure},
		{name: "upstream bare 404", err: badStatus(404), want: OutcomeFailure},
		{name: "upstream 404 model not found", err: upstream("no such model", "invalid_request_error", "model_not_found", 404), want: OutcomeFailure},
		{name: "upstream 408", err: badStatus(408), want: OutcomeFailure},
		{name: "upstream rate limit", err: types.InitOpenAIError("rate_limit_exceeded", 429), want: OutcomeFailure},
		{name: "upstream quota", err: types.InitOpenAIError("insufficient_quota", 429), want: OutcomeFailure},
		{name: "upstream gateway quota", err: types.InitOpenAIError(types.ErrorCodeInsufficientUserQuota, 403), want: OutcomeFailure},
		{name: "upstream 500", err: types.InitOpenAIError("unknown", 500), want: OutcomeFailure},
		{name: "upstream 504", err: badStatus(504), want: OutcomeFailure},
		{name: "upstream 524", err: badStatus(524), want: OutcomeFailure},
		{name: "200 with a server error", err: upstream("boom", "server_error", "", 500), want: OutcomeFailure},
		{name: "200 with a body that is not JSON", err: types.NewOpenAIError(errors.New("invalid character"), types.ErrorCodeBadResponseBody, 500), want: OutcomeFailure},
		{name: "body read failure", err: types.NewOpenAIError(errors.New("unexpected EOF"), types.ErrorCodeReadResponseBodyFailed, 500), want: OutcomeFailure},
		{name: "network failure", err: types.NewOpenAIError(errors.New("connection refused"), types.ErrorCodeDoRequestFailed, 500), want: OutcomeFailure},
		{name: "relay timeout", err: types.NewOpenAIError(context.DeadlineExceeded, types.ErrorCodeDoRequestFailed, 504), want: OutcomeFailure},
		// R7: streams that ended without an error.
		{name: "completed", stream: terminal((*relaycommon.StreamStatus).MarkCompleted, relaycommon.StreamEndReasonEOF), answered: true, want: OutcomeSuccess},
		{name: "output limit", stream: terminal(func(s *relaycommon.StreamStatus) { s.MarkIncomplete("max_output_tokens") }, relaycommon.StreamEndReasonEOF), answered: true, want: OutcomeSuccess},
		{name: "content filter", stream: terminal(func(s *relaycommon.StreamStatus) { s.MarkIncomplete("content_filter") }, relaycommon.StreamEndReasonEOF), answered: true, want: OutcomeSuccess},
		{name: "incomplete for another reason", stream: terminal(func(s *relaycommon.StreamStatus) { s.MarkIncomplete("golden_reason") }, relaycommon.StreamEndReasonEOF), want: OutcomeSuccess},
		{name: "client cancel", stream: terminal((*relaycommon.StreamStatus).MarkCancelled, relaycommon.StreamEndReasonEOF), answered: true, want: OutcomeIgnored},
		{name: "client gone", stream: end(relaycommon.StreamEndReasonClientGone, context.Canceled), answered: true, want: OutcomeIgnored},
		{name: "ping failure", stream: end(relaycommon.StreamEndReasonPingFail, errors.New("broken pipe")), want: OutcomeIgnored},
		{name: "deadline before data", stream: end(relaycommon.StreamEndReasonClientGone, context.DeadlineExceeded), want: OutcomeFailure},
		{name: "deadline after data", stream: end(relaycommon.StreamEndReasonClientGone, context.DeadlineExceeded), answered: true, want: OutcomeSuccess},
		{name: "data then EOF without terminal", stream: cutShort(relaycommon.StreamEndReasonEOF), answered: true, want: OutcomeSuccess},
		{name: "no data then EOF without terminal", stream: cutShort(relaycommon.StreamEndReasonEOF), want: OutcomeFailure},
		{name: "data then streaming timeout", stream: cutShort(relaycommon.StreamEndReasonTimeout), answered: true, want: OutcomeSuccess},
		{name: "no data then streaming timeout", stream: cutShort(relaycommon.StreamEndReasonTimeout), want: OutcomeFailure},
		{name: "no data then scanner error", stream: cutShort(relaycommon.StreamEndReasonScannerErr), want: OutcomeFailure},
		{name: "no data then panic", stream: cutShort(relaycommon.StreamEndReasonPanic), want: OutcomeFailure},
		{name: "done marker only", stream: cutShort(relaycommon.StreamEndReasonDone), want: OutcomeSuccess},
		{name: "soft errors with data", stream: func(s *relaycommon.StreamStatus) {
			s.RecordError("invalid character")
			s.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
		}, answered: true, want: OutcomeSuccess},
		{name: "soft errors without data", stream: func(s *relaycommon.StreamStatus) {
			s.RecordError("invalid character")
			s.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
		}, want: OutcomeFailure},
		{name: "clean end of a protocol without terminal", stream: end(relaycommon.StreamEndReasonHandlerStop, nil), want: OutcomeSuccess},
		// R8.
		{name: "non-stream success", want: OutcomeSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().Add(-time.Second)
			info := &relaycommon.RelayInfo{StartTime: start, PerformanceBusinessRejection: tc.rejection, LastError: tc.lastErr}
			if tc.answered {
				info.FirstResponseTime = start.Add(100 * time.Millisecond)
			}
			if tc.stream != nil {
				info.IsStream = true
				info.StreamStatus = relaycommon.NewStreamStatus()
				tc.stream(info.StreamStatus)
			}
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			assert.Equal(t, tc.want, ClassifyRelayOutcome(ctx, info, tc.err))
		})
	}
	assert.Equal(t, OutcomeIgnored, ClassifyRelayOutcome(context.Background(), nil, nil))
}

func TestPerformanceWindowIncludesCurrentHour(t *testing.T) {
	now := time.Date(2026, 9, 14, 12, 37, 0, 0, time.UTC)
	start, end := queryWindow(now, 24)
	assert.Equal(t, time.Date(2026, 9, 13, 13, 0, 0, 0, time.UTC).Unix(), start)
	assert.Equal(t, now.Unix(), end)
}

// A status point weighs the buckets merged into it by their requests, an
// empty bucket is no point, and an unknown length counts as an hour. (The
// point grid and the coarser rows of a switch are checked on the databases
// in TestQuerySummaryAllStatusPointsFollowTheBucketSize.)
func TestStatusSeriesWeightsMergedBuckets(t *testing.T) {
	buckets := map[int64]counters{
		3600:  {requestCount: 100, successCount: 100},
		3900:  {requestCount: 1},
		7200:  {requestCount: 1, successCount: 1},
		10800: {},
	}
	assert.Equal(t, []SuccessRatePoint{{Ts: 3600, SuccessRate: 99.01}, {Ts: 7200, SuccessRate: 100}}, statusSeries(buckets, 3600))
	assert.Equal(t, []SuccessRatePoint{{Ts: 3600, SuccessRate: 100}, {Ts: 3900, SuccessRate: 0}, {Ts: 7200, SuccessRate: 100}}, statusSeries(buckets, 300))
	assert.Equal(t, statusSeries(buckets, 3600), statusSeries(buckets, 0))
	assert.Nil(t, statusSeries(map[int64]counters{300: {}}, 300))
}

func TestClassifyChannelTestOutcome(t *testing.T) {
	// A channel's status code mapping, applied as service.ResetStatusCode
	// applies {"400":"503","500":"400"}.
	mapping := func(upstream *types.NewAPIError) {
		switch upstream.StatusCode {
		case 400:
			upstream.StatusCode = 503
		case 500:
			upstream.StatusCode = 400
		}
	}
	for _, tc := range []struct {
		name    string
		err     *types.NewAPIError
		mapping func(*types.NewAPIError)
		want    Outcome
	}{
		{"success", nil, nil, OutcomeSuccess},
		{"channel not selectable", types.NewError(errors.New("disabled"), types.ErrorCodeGetChannelFailed), nil, OutcomeIgnored},
		{"every key disabled", types.NewErrorWithStatusCode(errors.New("no enabled keys"), types.ErrorCodeChannelNoAvailableKey, 500), nil, OutcomeIgnored},
		{"relay info", types.NewError(errors.New("bad"), types.ErrorCodeGenRelayInfoFailed), nil, OutcomeIgnored},
		{"marshal", types.NewError(errors.New("bad"), types.ErrorCodeJsonMarshalFailed), nil, OutcomeIgnored},
		{"model mapping", types.NewError(errors.New("bad"), types.ErrorCodeChannelModelMappedError), nil, OutcomeIgnored},
		{"conversion", types.NewErrorWithStatusCode(errors.New("bad"), types.ErrorCodeConvertRequestFailed, 400), nil, OutcomeIgnored},
		{"api type", types.NewError(errors.New("bad"), types.ErrorCodeInvalidApiType), nil, OutcomeIgnored},
		{"token count", types.NewError(errors.New("bad"), types.ErrorCodeCountTokenFailed), nil, OutcomeIgnored},
		{"unpriced model", types.NewError(errors.New("golden-unpriced"), types.ErrorCodeModelPriceError, types.ErrOptionWithStatusCode(400)), nil, OutcomeIgnored},
		{"parameter override", types.NewError(errors.New("bad"), types.ErrorCodeChannelParamOverrideInvalid), nil, OutcomeIgnored},
		{"NovelAI key busy", types.NewErrorWithStatusCode(errors.New("busy"), types.ErrorCodeNovelAIKeyBusy, 429), nil, OutcomeIgnored},
		{"Gemini free key busy", types.NewErrorWithStatusCode(errors.New("busy"), types.ErrorCodeGeminiFreeKeyBusy, 429), nil, OutcomeIgnored},
		{"local rejection", types.NewErrorWithStatusCode(errors.New("words"), types.ErrorCodeSensitiveWordsDetected, 400), nil, OutcomeIgnored},
		{"upstream 400", types.InitOpenAIError("golden_invalid", 400), nil, OutcomeSuccess},
		{"upstream invalid request", types.WithOpenAIError(types.OpenAIError{Type: "invalid_request_error", Code: "bad"}, 422), nil, OutcomeSuccess},
		{"Gemini API key not valid as 400", types.WithOpenAIError(types.OpenAIError{Message: "API key not valid. Please pass a valid API key.", Code: "400"}, 400), nil, OutcomeFailure},
		{"upstream 401", types.InitOpenAIError("invalid_api_key", 401), nil, OutcomeFailure},
		{"upstream bare 404", types.NewOpenAIError(errors.New("bad response status code 404"), types.ErrorCodeBadResponseStatusCode, 404), nil, OutcomeFailure},
		{"upstream 429", types.InitOpenAIError("rate_limit_exceeded", 429), nil, OutcomeFailure},
		{"upstream 500", types.InitOpenAIError("unknown", 500), nil, OutcomeFailure},
		{"connection failure", types.NewOpenAIError(errors.New("connection refused"), types.ErrorCodeDoRequestFailed, 500), nil, OutcomeFailure},
		{"200 with an error member", types.NewOpenAIError(errors.New("upstream error: golden failure"), types.ErrorCodeBadResponseBody, 500), nil, OutcomeFailure},
		{"Gemini answer without candidates", func() *types.NewAPIError {
			err := types.NewOpenAIError(errors.New("empty response from Gemini API"), types.ErrorCodeEmptyResponse, 500)
			relaycommon.MarkEmptyAnswer(err)
			return err
		}(), nil, OutcomeSuccess},
		{"200 without candidates that is no answer", types.NewOpenAIError(errors.New("empty response from Gemini API"), types.ErrorCodeEmptyResponse, 500), nil, OutcomeFailure},
		{"upstream 403 with invalid_request_error", types.WithOpenAIError(types.OpenAIError{Message: "Missing scopes", Type: "invalid_request_error"}, 403), nil, OutcomeFailure},
		{"other local failure", types.NewError(errors.New("bad"), types.ErrorCodeBadResponse), nil, OutcomeFailure},
		// The relay classifies an upstream answer after the channel's mapping.
		{"upstream 400 mapped to 503", types.InitOpenAIError("golden_invalid", 400), mapping, OutcomeFailure},
		{"upstream 500 mapped to 400", types.InitOpenAIError("unknown", 500), mapping, OutcomeSuccess},
		{"wrapped upstream 400 mapped to 503", types.NewOpenAIError(types.InitOpenAIError("golden_invalid", 400), types.ErrorCodeBadResponse, 500), mapping, OutcomeFailure},
		{"connection failure is not mapped", types.NewOpenAIError(errors.New("connection refused"), types.ErrorCodeDoRequestFailed, 500), mapping, OutcomeFailure},
		{"unmapped status", types.InitOpenAIError("rate_limit_exceeded", 429), mapping, OutcomeFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.err == nil {
				assert.Equal(t, tc.want, ClassifyChannelTestOutcome(nil, tc.mapping))
				return
			}
			status := rootAPIError(tc.err).StatusCode
			assert.Equal(t, tc.want, ClassifyChannelTestOutcome(tc.err, tc.mapping))
			assert.Equal(t, status, rootAPIError(tc.err).StatusCode, "the test's error keeps its status")
		})
	}
}

func TestRecentHistoryRejectsOversizedModelLists(t *testing.T) {
	_, err := QuerySummaryAll(24, nil, make([]string, 51)...)
	require.EqualError(t, err, "Invalid parameters")
}

// Terminal task sampling: success/failure counts, end-to-end latency, and
// token throughput only for successful tasks that report tokens.
func TestRecordTaskResultSamplesTerminalTasks(t *testing.T) {
	hotBuckets.Clear()
	t.Cleanup(func() { hotBuckets.Clear() })
	now := time.Now().Unix()
	RecordTaskResult(&model.Task{
		Status:     model.TaskStatusSuccess,
		Group:      "a",
		SubmitTime: now - 120,
		StartTime:  now - 100,
		FinishTime: now,
		Properties: model.Properties{OriginModelName: "video-model"},
	}, &relaycommon.TaskInfo{TotalTokens: 5000})
	RecordTaskResult(&model.Task{
		Status:     model.TaskStatusFailure,
		Group:      "a",
		SubmitTime: now - 60,
		FinishTime: now,
		Properties: model.Properties{OriginModelName: "video-model"},
	}, relaycommon.FailTaskInfo("boom"))
	RecordTaskResult(&model.Task{Status: model.TaskStatusSuccess, FinishTime: now}, nil)

	assert.Equal(t, map[bucketKey]counters{
		{model: "video-model", group: "a"}: {
			requestCount:   2,
			successCount:   1,
			totalLatencyMs: 180000,
			outputTokens:   5000,
			generationMs:   100000,
		},
	}, mergedHotBuckets())
}

// A stream's throughput counts from its first response. One whose output
// reached the client whole once upstream had made it (a NovelAI image
// relayed as a stream) counts over the whole request, as a non-stream
// response does, not over the moment its write took.
func TestRecordRelayResultThroughputWindow(t *testing.T) {
	hotBuckets.Clear()
	t.Cleanup(func() { hotBuckets.Clear() })
	for _, whole := range []bool{false, true} {
		RecordRelayResult(context.Background(), &relaycommon.RelayInfo{
			OriginModelName: "image-model", UsingGroup: fmt.Sprintf("whole-%t", whole), IsStream: true,
			StartTime: time.Now().Add(-10 * time.Second), FirstResponseTime: time.Now().Add(-20 * time.Millisecond),
			PerformanceOutputTokens: 1245, PerformanceWholeOutput: whole,
		}, nil)
	}

	buckets := mergedHotBuckets()
	streamed, whole := buckets[bucketKey{model: "image-model", group: "whole-false"}], buckets[bucketKey{model: "image-model", group: "whole-true"}]
	assert.Equal(t, int64(1245), whole.outputTokens)
	assert.GreaterOrEqual(t, whole.generationMs, int64(10_000), "1245 tokens over the 10 s request, about 124 t/s")
	assert.Less(t, streamed.generationMs, int64(5_000), "a stream generates after its first response")
	assert.Equal(t, int64(1), whole.ttftCount, "the time to the images is still the stream's first response")
}

// Immediate submit results: only successes are sampled, timed from relay start.
func TestRecordImmediateTaskResultSamplesSuccessOnly(t *testing.T) {
	hotBuckets.Clear()
	t.Cleanup(func() { hotBuckets.Clear() })
	info := &relaycommon.RelayInfo{OriginModelName: "image-model", UsingGroup: "a", StartTime: time.Now().Add(-2 * time.Second)}
	RecordImmediateTaskResult(info, &relaycommon.TaskInfo{Status: model.TaskStatusSuccess, TotalTokens: 4096})
	RecordImmediateTaskResult(info, relaycommon.FailTaskInfo("boom"))
	RecordImmediateTaskResult(info, &relaycommon.TaskInfo{Status: model.TaskStatusInProgress})
	RecordImmediateTaskResult(info, nil)

	merged := mergedHotBuckets()
	require.Len(t, merged, 1)
	got := merged[bucketKey{model: "image-model", group: "a"}]
	assert.GreaterOrEqual(t, got.totalLatencyMs, int64(2000))
	assert.Equal(t, counters{
		requestCount:   1,
		successCount:   1,
		totalLatencyMs: got.totalLatencyMs,
		outputTokens:   4096,
		generationMs:   got.totalLatencyMs,
	}, got)
}

func mergedHotBuckets() map[bucketKey]counters {
	merged := map[bucketKey]counters{}
	hotBuckets.Range(func(key, value any) bool {
		k := key.(bucketKey)
		k.bucketTs = 0
		mergeCounters(merged, k, value.(*hotBucket).snapshot())
		return true
	})
	return merged
}

// TEST_PERF_MYSQL_DSN / TEST_PERF_POSTGRES_DSN optionally run the aggregation
// against isolated real MySQL/PostgreSQL databases. Hourly buckets over a
// status window of 168 hours.
func TestPerformanceAggregationAndFlush(t *testing.T) {
	usePerfBucketTime(t, "hour")
	usePerfStatusWindow(t, 7*24)
	for _, dialect := range []struct{ name, env string }{
		{"sqlite", ""}, {"mysql", "TEST_PERF_MYSQL_DSN"}, {"postgres", "TEST_PERF_POSTGRES_DSN"},
	} {
		t.Run(dialect.name, func(t *testing.T) {
			dsn := ""
			if dialect.env != "" {
				dsn = os.Getenv(dialect.env)
				if dsn == "" {
					t.Skip("isolated test database DSN is not configured")
				}
			}
			t.Setenv("SQL_DSN", dsn)
			oldDB, oldPath, oldMaster, oldRedis := model.DB, common.SQLitePath, common.IsMasterNode, common.RedisEnabled
			oldType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
			common.SQLitePath, common.IsMasterNode, common.RedisEnabled = filepath.Join(t.TempDir(), "perf.db"), false, false
			hotBuckets.Clear()
			t.Cleanup(func() {
				model.DB, common.SQLitePath, common.IsMasterNode, common.RedisEnabled = oldDB, oldPath, oldMaster, oldRedis
				common.SetDatabaseTypes(oldType, oldLogType)
				hotBuckets.Clear()
			})
			require.NoError(t, model.InitDB())
			db := model.DB
			sqlDB, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
			require.NoError(t, db.Migrator().DropTable(&model.PerfMetric{}))
			require.NoError(t, db.AutoMigrate(&model.PerfMetric{}))
			versionQuery := "SELECT version()"
			if dialect.name == "sqlite" {
				versionQuery = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database version: %s", version)

			now := time.Now()
			start, _ := queryWindow(now, 24)
			hour := now.Unix() - now.Unix()%3600 - 3600
			// Historical counters remain usable without reclassification or migration.
			for _, row := range []model.PerfMetric{
				{ModelName: "test-model", Group: "a", BucketTs: hour, RequestCount: 100, SuccessCount: 100, TotalLatencyMs: 100000, TtftCount: 100, TtftSumMs: 10000, OutputTokens: 200, GenerationMs: 40000},
				{ModelName: "test-model", Group: "inactive", BucketTs: hour, RequestCount: 100},
				{ModelName: "test-model", Group: "a", BucketTs: start - 3600, RequestCount: 100},
			} {
				require.NoError(t, model.UpsertPerfMetric(&row))
			}
			groups := []string{"a", "b"}

			// The site's own rejection is no sample.
			RecordRelayResult(context.Background(), &relaycommon.RelayInfo{OriginModelName: "test-model", UsingGroup: "b", StartTime: now}, types.NewError(errors.New("quota"), types.ErrorCodeInsufficientUserQuota))
			locallyRejected, err := QuerySummaryAll(24, groups)
			require.NoError(t, err)
			require.NotNil(t, locallyRejected.Summary)
			assert.Equal(t, 100.0, locallyRejected.Summary.SuccessRate)

			failure := &hotBucket{counts: sampleCounters(Sample{LatencyMs: 2000})}
			hotBuckets.Store(bucketKey{model: "test-model", group: "b", bucketTs: hour}, failure)
			before, err := Query(QueryParams{Model: "test-model", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			require.NotNil(t, before.Summary)
			assert.Equal(t, Summary{SuccessRate: 99.01, AvgLatencyMs: 1009, AvgTps: 5}, *before.Summary)
			assert.Equal(t, start, before.WindowStart)
			require.Len(t, before.Series, 1)
			assert.Equal(t, hour, before.Series[0].Ts)
			assert.InDelta(t, 99.01, before.Series[0].SuccessRate, 0.01)
			require.Len(t, before.Groups, 2)

			summary, err := QuerySummaryAll(24, groups)
			require.NoError(t, err)
			assert.Equal(t, before.Summary, summary.Summary)
			require.Len(t, summary.Models, 1)
			assert.Equal(t, 99.01, summary.Models[0].SuccessRate)
			assert.Equal(t, 99.01, summary.Models[0].RecentSuccessSeries[0].SuccessRate)
			encoded, err := common.Marshal(summary)
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), "request_count")
			assert.NotContains(t, string(encoded), "success_count")

			flushHotBuckets(time.Now())
			flushHotBuckets(time.Now())
			after, err := Query(QueryParams{Model: "test-model", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			assert.Equal(t, before.Summary, after.Summary)
			assert.Equal(t, before.Series, after.Series)

			RecordRelayResult(context.Background(), &relaycommon.RelayInfo{OriginModelName: "test-model", UsingGroup: "a", StartTime: now}, types.NewErrorWithStatusCode(errors.New("words"), types.ErrorCodeSensitiveWordsDetected, 400))
			after, err = Query(QueryParams{Model: "test-model", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			assert.Equal(t, before.Summary, after.Summary)
			onlyA, err := Query(QueryParams{Model: "test-model", Group: "a", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			assert.Equal(t, 100.0, onlyA.Summary.SuccessRate)
			empty, err := Query(QueryParams{Model: "missing", Hours: 24, AllowedGroups: groups})
			require.NoError(t, err)
			assert.Nil(t, empty.Summary)
			assert.Empty(t, empty.Series)

			require.NoError(t, model.UpsertPerfMetric(&model.PerfMetric{ModelName: "second-model", Group: "a", BucketTs: hour, RequestCount: 1}))
			combined, err := QuerySummaryAll(24, groups)
			require.NoError(t, err)
			assert.Equal(t, 98.04, combined.Summary.SuccessRate)
			assert.Equal(t, 99.01, combined.Models[0].SuccessRate)

			t.Run("recent models are summarized over their status points", func(t *testing.T) {
				// Hourly buckets over a week are 56 points of three hours; rows
				// on those points, the oldest four before the window.
				const pointSeconds = 3 * 3600
				point := now.Unix() - now.Unix()%pointSeconds
				for i := range 56 + 4 {
					require.NoError(t, model.UpsertPerfMetric(&model.PerfMetric{
						ModelName: "history-model", Group: "a", BucketTs: point - int64(i+1)*pointSeconds,
						RequestCount: 1, SuccessCount: 1,
					}))
				}
				for _, row := range []model.PerfMetric{
					{ModelName: "history-model", Group: "a", BucketTs: point, RequestCount: 100, SuccessCount: 100},
					{ModelName: "history-model", Group: "inactive", BucketTs: point, RequestCount: 100},
					{ModelName: "history-model", Group: "a", BucketTs: hour + 2*3600, RequestCount: 1},
					{ModelName: "history-idle", Group: "a", BucketTs: point - 3*24*3600, RequestCount: 1},
					{ModelName: "history-hidden", Group: "inactive", BucketTs: point - 3*24*3600, RequestCount: 1},
				} {
					require.NoError(t, model.UpsertPerfMetric(&row))
				}
				// A point whose only row has no requests is no point.
				require.NoError(t, db.Create(&model.PerfMetric{ModelName: "history-idle", Group: "a", BucketTs: point - 2*24*3600}).Error)
				hotBuckets.Store(bucketKey{model: "history-model", group: "b", bucketTs: point}, &hotBucket{counts: sampleCounters(Sample{})})
				hotBuckets.Store(bucketKey{model: "history-hot", group: "a", bucketTs: point}, &hotBucket{counts: sampleCounters(Sample{Success: true})})
				hotBuckets.Store(bucketKey{model: "history-hidden", group: "inactive", bucketTs: point}, &hotBucket{counts: sampleCounters(Sample{})})

				window, err := QuerySummaryAll(24, groups)
				require.NoError(t, err)
				history, err := QuerySummaryAll(24, groups, "history-model", "history-idle", "history-hidden", "history-hot", "missing")
				require.NoError(t, err)
				assert.Equal(t, window.WindowStart, history.WindowStart)
				assert.Equal(t, int64(3600), history.BucketSeconds)
				assert.Equal(t, int64(pointSeconds), history.StatusPointSeconds)
				assert.Equal(t, 56, history.StatusPointCount)
				summaries := lo.KeyBy(history.Models, func(m ModelSummary) string { return m.ModelName })
				// The 55 older points of the window, and the current one with
				// 100 successes and the hot failure.
				assert.Equal(t, int64(156), summaries["history-model"].RequestCount)
				assert.Equal(t, 99.36, summaries["history-model"].SuccessRate)
				assert.Equal(t, int64(1), summaries["history-idle"].RequestCount)
				assert.Equal(t, 0.0, summaries["history-idle"].SuccessRate)
				assert.NotContains(t, summaries, "history-hidden")
				points := history.RecentSuccessSeries["history-model"]
				expected := make([]SuccessRatePoint, 0, 56)
				for i := 55; i > 0; i-- {
					expected = append(expected, SuccessRatePoint{Ts: point - int64(i)*pointSeconds, SuccessRate: 100})
				}
				expected = append(expected, SuccessRatePoint{Ts: point, SuccessRate: 99.01})
				assert.Equal(t, expected, points)
				assert.Equal(t, []SuccessRatePoint{{Ts: point - 3*24*3600, SuccessRate: 0}}, history.RecentSuccessSeries["history-idle"])
				assert.Equal(t, []SuccessRatePoint{{Ts: point, SuccessRate: 100}}, history.RecentSuccessSeries["history-hot"])
				assert.Empty(t, history.RecentSuccessSeries["history-hidden"])
				assert.Empty(t, history.RecentSuccessSeries["missing"])

				denied, err := QuerySummaryAll(24, []string{}, "history-model", "history-hidden")
				require.NoError(t, err)
				assert.Empty(t, denied.RecentSuccessSeries)
				flushHotBuckets(time.Now())
				persisted, err := QuerySummaryAll(24, groups, "history-model", "history-hot")
				require.NoError(t, err)
				assert.Equal(t, points, persisted.RecentSuccessSeries["history-model"])
				assert.Equal(t, history.RecentSuccessSeries["history-hot"], persisted.RecentSuccessSeries["history-hot"])
			})

			t.Run("recent history stops at the start of the status window even with fewer points than the limit", func(t *testing.T) {
				historyStart := statusWindowStart(now, 7*24, 3600)
				for _, row := range []model.PerfMetric{
					{ModelName: "history-boundary", Group: "a", BucketTs: historyStart, RequestCount: 1, SuccessCount: 1},
					{ModelName: "history-boundary", Group: "a", BucketTs: historyStart - 3600, RequestCount: 1},
					{ModelName: "history-expired", Group: "a", BucketTs: historyStart - 3600, RequestCount: 1},
				} {
					require.NoError(t, model.UpsertPerfMetric(&row))
				}
				hotBuckets.Store(bucketKey{model: "history-hot-expired", group: "a", bucketTs: historyStart - 3600}, &hotBucket{counts: sampleCounters(Sample{Success: true})})
				hotBuckets.Store(bucketKey{model: "history-hot-boundary", group: "a", bucketTs: historyStart}, &hotBucket{counts: sampleCounters(Sample{Success: true})})

				history, err := QuerySummaryAll(24, groups, "history-boundary", "history-expired", "history-hot-expired", "history-hot-boundary")
				require.NoError(t, err)
				assert.Equal(t, []SuccessRatePoint{{Ts: historyStart, SuccessRate: 100}}, history.RecentSuccessSeries["history-boundary"])
				assert.Equal(t, []SuccessRatePoint{{Ts: historyStart, SuccessRate: 100}}, history.RecentSuccessSeries["history-hot-boundary"])
				assert.Empty(t, history.RecentSuccessSeries["history-expired"])
				assert.Empty(t, history.RecentSuccessSeries["history-hot-expired"])
			})
		})
	}
}

// storedTotals sums the perf_metrics rows of one model and group.
func storedTotals(t *testing.T, modelName, group string) counters {
	t.Helper()
	rows, err := model.GetPerfMetrics(modelName, group, 0, math.MaxInt64)
	require.NoError(t, err)
	total := counters{}
	for _, row := range rows {
		require.LessOrEqual(t, row.SuccessCount, row.RequestCount)
		total.requestCount += row.RequestCount
		total.successCount += row.SuccessCount
		total.totalLatencyMs += row.TotalLatencyMs
	}
	return total
}

// hotTotals sums this node's buckets of one model and group, and whether
// any of them is held in memory.
func hotTotals(modelName, group string) (counters, bool) {
	total, held := counters{}, false
	hotBuckets.Range(func(key, value any) bool {
		k := key.(bucketKey)
		if k.model == modelName && k.group == group {
			held = true
			snap := value.(*hotBucket).snapshot()
			total.requestCount += snap.requestCount
			total.successCount += snap.successCount
			total.totalLatencyMs += snap.totalLatencyMs
		}
		return true
	})
	return total, held
}

// TestFlushWritesEveryHotBucket: a flush writes the current bucket too, adding
// to what is stored, and a reading after it counts the stored part and the
// part recorded since exactly once; a failed write keeps the counters for a
// later flush, which writes them once; an ended bucket with nothing left
// leaves memory, and a writer that still held it lands in a new bucket.
func TestFlushWritesEveryHotBucket(t *testing.T) {
	usePerfBucketTime(t, "5min")
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			groups := []string{"default"}
			// Every flush judges which buckets have ended by the time the test
			// began, so a period that ends while it runs cannot remove the
			// bucket it records in.
			now := time.Now()

			Record(Sample{Model: "active", Group: "default", LatencyMs: 100, Success: true})
			Record(Sample{Model: "active", Group: "default", LatencyMs: 100, Success: true})
			Record(Sample{Model: "active", Group: "default", LatencyMs: 100})
			flushHotBuckets(now)
			assert.Equal(t, counters{requestCount: 3, successCount: 2, totalLatencyMs: 300}, storedTotals(t, "active", "default"))
			remainder, held := hotTotals("active", "default")
			assert.True(t, held, "the current bucket stays in memory")
			assert.Equal(t, counters{}, remainder)

			Record(Sample{Model: "active", Group: "default", LatencyMs: 100})
			for range 2 {
				summary, err := QuerySummaryAll(1, groups, "active")
				require.NoError(t, err)
				require.Len(t, summary.Models, 1)
				assert.Equal(t, int64(4), summary.Models[0].RequestCount)
				assert.Equal(t, 50.0, summary.Models[0].SuccessRate)
				detail, err := Query(QueryParams{Model: "active", Hours: 2, AllowedGroups: groups})
				require.NoError(t, err)
				require.NotNil(t, detail.Summary)
				assert.Equal(t, 50.0, detail.Summary.SuccessRate)
				assert.Equal(t, int64(300), detail.BucketSeconds)
				flushHotBuckets(now)
			}
			assert.Equal(t, counters{requestCount: 4, successCount: 2, totalLatencyMs: 400}, storedTotals(t, "active", "default"))

			// A failed write puts the counters back; the next flush writes them once.
			Record(Sample{Model: "active", Group: "default", LatencyMs: 50, Success: true})
			require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics", "perf_metrics_away"))
			flushHotBuckets(now)
			require.NoError(t, model.DB.Migrator().RenameTable("perf_metrics_away", "perf_metrics"))
			remainder, _ = hotTotals("active", "default")
			assert.Equal(t, counters{requestCount: 1, successCount: 1, totalLatencyMs: 50}, remainder)
			flushHotBuckets(now)
			flushHotBuckets(now)
			assert.Equal(t, counters{requestCount: 5, successCount: 3, totalLatencyMs: 450}, storedTotals(t, "active", "default"))

			// An ended bucket: written, then removed once a flush finds it empty.
			ended := bucketKey{model: "ended", group: "default", bucketTs: bucketStart(now.Unix()) - 600}
			addHotCounters(ended, counters{requestCount: 1, successCount: 1})
			value, ok := hotBuckets.Load(ended)
			require.True(t, ok)
			stale := value.(*hotBucket)
			flushHotBuckets(now)
			_, ok = hotBuckets.Load(ended)
			assert.True(t, ok, "kept until a flush finds it empty")
			flushHotBuckets(now)
			_, ok = hotBuckets.Load(ended)
			assert.False(t, ok, "an ended, empty bucket leaves memory")
			_, held = hotTotals("active", "default")
			assert.True(t, held, "the current bucket stays")
			// A writer that loaded the bucket before it left is refused and
			// lands in a new bucket.
			assert.False(t, stale.addCounters(counters{requestCount: 1}))
			addHotCounters(ended, counters{requestCount: 1})
			value, ok = hotBuckets.Load(ended)
			require.True(t, ok)
			assert.NotSame(t, stale, value.(*hotBucket))
			flushHotBuckets(now)
			assert.Equal(t, counters{requestCount: 2, successCount: 1}, storedTotals(t, "ended", "default"))
		})
	}
}

// TestHotBucketReadingsStayConsistentDuringFlushes records samples from
// several goroutines while flushes drain the buckets and readings add the
// stored rows to what memory holds. No reading shows more successes than
// requests, none counts more requests than were recorded, and in the end the
// database holds every sample exactly once.
func TestHotBucketReadingsStayConsistentDuringFlushes(t *testing.T) {
	usePerfBucketTime(t, "5min")
	for _, dialect := range perfTestDialects {
		t.Run(dialect.name, func(t *testing.T) {
			usePerfTestDatabase(t, dialect.name, dialect.env)
			const writers, samplesPerWriter = 4, 5000
			var recorded atomic.Int64
			var writing sync.WaitGroup
			for w := range writers {
				writing.Go(func() {
					for i := range samplesPerWriter {
						recorded.Add(1)
						Record(Sample{Model: "busy", Group: "default", LatencyMs: 10, Success: (w+i)%2 == 0})
					}
				})
			}
			done := make(chan struct{})
			go func() {
				writing.Wait()
				close(done)
			}()
			readings := 0
			for finished := false; !finished; {
				select {
				case <-done:
					finished = true
				default:
				}
				flushHotBuckets(time.Now())
				stored := storedTotals(t, "busy", "default")
				hot, _ := hotTotals("busy", "default")
				require.LessOrEqual(t, hot.successCount, hot.requestCount)
				require.LessOrEqual(t, stored.successCount+hot.successCount, stored.requestCount+hot.requestCount)
				require.LessOrEqual(t, stored.requestCount+hot.requestCount, recorded.Load())
				readings++
			}
			flushHotBuckets(time.Now())
			t.Logf("readings during the writes: %d", readings)
			assert.Equal(t, counters{requestCount: writers * samplesPerWriter, successCount: writers * samplesPerWriter / 2, totalLatencyMs: 10 * writers * samplesPerWriter},
				storedTotals(t, "busy", "default"))
			remainder, _ := hotTotals("busy", "default")
			assert.Equal(t, counters{}, remainder)
		})
	}
}
