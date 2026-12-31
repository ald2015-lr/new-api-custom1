package types

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
)

type OpenAIError struct {
	Message  string          `json:"message"`
	Type     string          `json:"type"`
	Param    string          `json:"param"`
	Code     any             `json:"code"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

type ClaudeError struct {
	Type    string `json:"type,omitempty"`
	Message string `json:"message,omitempty"`
}

type ErrorType string

const (
	ErrorTypeNewAPIError     ErrorType = "new_api_error"
	ErrorTypeOpenAIError     ErrorType = "openai_error"
	ErrorTypeClaudeError     ErrorType = "claude_error"
	ErrorTypeMidjourneyError ErrorType = "midjourney_error"
	ErrorTypeGeminiError     ErrorType = "gemini_error"
	ErrorTypeRerankError     ErrorType = "rerank_error"
	ErrorTypeUpstreamError   ErrorType = "upstream_error"
)

type ErrorCode string

const (
	ErrorCodeInvalidRequest         ErrorCode = "invalid_request"
	ErrorCodeSensitiveWordsDetected ErrorCode = "sensitive_words_detected"
	ErrorCodeRequestRejected        ErrorCode = "request_rejected"
	ErrorCodeRequestPluginFailed    ErrorCode = "request_plugin_failed"
	ErrorCodeResponseRejected       ErrorCode = "response_rejected"
	ErrorCodeViolationFeeGrokCSAM   ErrorCode = "violation_fee.grok.csam"
	// ErrorCodeNovelAIKeyBusy is the relay's own capacity limit on a NovelAI
	// channel: every key of the channel is generating with a full queue, the
	// wait for a key ran out, or the queues stopped for shutdown. The request
	// never reached NovelAI. It may be retried on another channel, and it is
	// never a reason to disable a channel or a key.
	ErrorCodeNovelAIKeyBusy ErrorCode = "novelai_key_busy"
	// ErrorCodeGeminiFreeKeyBusy is the relay's own limit on a Gemini channel
	// in free key mode: the model is not on the free tier, no key has room
	// for the request, or the request is larger than a key may send in a
	// minute; it also marks Google's free tier answers once every key the
	// request could try was refused. It may be retried on another channel,
	// and it is never a reason to disable a channel or a key.
	ErrorCodeGeminiFreeKeyBusy ErrorCode = "gemini_free_key_busy"

	// new api error
	ErrorCodeCountTokenFailed   ErrorCode = "count_token_failed"
	ErrorCodeModelPriceError    ErrorCode = "model_price_error"
	ErrorCodeInvalidApiType     ErrorCode = "invalid_api_type"
	ErrorCodeJsonMarshalFailed  ErrorCode = "json_marshal_failed"
	ErrorCodeDoRequestFailed    ErrorCode = "do_request_failed"
	ErrorCodeGetChannelFailed   ErrorCode = "get_channel_failed"
	ErrorCodeGenRelayInfoFailed ErrorCode = "gen_relay_info_failed"

	// channel error
	ErrorCodeChannelNoAvailableKey        ErrorCode = "channel:no_available_key"
	ErrorCodeChannelParamOverrideInvalid  ErrorCode = "channel:param_override_invalid"
	ErrorCodeChannelHeaderOverrideInvalid ErrorCode = "channel:header_override_invalid"
	ErrorCodeChannelModelMappedError      ErrorCode = "channel:model_mapped_error"
	ErrorCodeChannelAwsClientError        ErrorCode = "channel:aws_client_error"
	ErrorCodeChannelInvalidKey            ErrorCode = "channel:invalid_key"
	ErrorCodeChannelResponseTimeExceeded  ErrorCode = "channel:response_time_exceeded"

	// client request error
	ErrorCodeReadRequestBodyFailed ErrorCode = "read_request_body_failed"
	ErrorCodeConvertRequestFailed  ErrorCode = "convert_request_failed"
	ErrorCodeAccessDenied          ErrorCode = "access_denied"

	// request error
	ErrorCodeBadRequestBody ErrorCode = "bad_request_body"

	// response error
	ErrorCodeReadResponseBodyFailed ErrorCode = "read_response_body_failed"
	ErrorCodeBadResponseStatusCode  ErrorCode = "bad_response_status_code"
	ErrorCodeBadResponse            ErrorCode = "bad_response"
	ErrorCodeBadResponseBody        ErrorCode = "bad_response_body"
	ErrorCodeEmptyResponse          ErrorCode = "empty_response"
	ErrorCodeAwsInvokeError         ErrorCode = "aws_invoke_error"
	ErrorCodeModelNotFound          ErrorCode = "model_not_found"
	ErrorCodePromptBlocked          ErrorCode = "prompt_blocked"

	// sql error
	ErrorCodeQueryDataError  ErrorCode = "query_data_error"
	ErrorCodeUpdateDataError ErrorCode = "update_data_error"

	// quota error
	ErrorCodeInsufficientUserQuota      ErrorCode = "insufficient_user_quota"
	ErrorCodePreConsumeTokenQuotaFailed ErrorCode = "pre_consume_token_quota_failed"
	// ErrorCodeServiceQuotaExhausted replaces the code of an upstream's
	// out-of-balance error on a channel that hides those errors (the
	// channel's upstream_quota_error_mask_enabled setting). It names no
	// upstream and does not tell the user that their own quota is short.
	ErrorCodeServiceQuotaExhausted ErrorCode = "service_quota_exhausted"

	// Content moderation of an OpenAI channel (its moderation_* settings).
	// A request with one of these codes was never sent upstream; it is not
	// retried on another channel, billed, or a reason to disable a channel
	// or key.
	ErrorCodeContentModerationFlagged     ErrorCode = "content_moderation_flagged"     // OpenAI flag or rule hit
	ErrorCodeContentModerationUnavailable ErrorCode = "content_moderation_unavailable" // the moderation call failed and the channel rejects on failure
	ErrorCodeContentModerationUnsupported ErrorCode = "content_moderation_unsupported" // the endpoint or the input cannot be moderated (Realtime, NovelAI-native, token prompts, ambiguous keys)
)

// IsContentModerationErrorCode reports whether code is one of the content
// moderation codes.
func IsContentModerationErrorCode(code ErrorCode) bool {
	switch code {
	case ErrorCodeContentModerationFlagged, ErrorCodeContentModerationUnavailable, ErrorCodeContentModerationUnsupported:
		return true
	}
	return false
}

type NewAPIError struct {
	Err            error
	RelayError     any
	skipRetry      bool
	recordErrorLog *bool
	errorType      ErrorType
	errorCode      ErrorCode
	localError     bool
	clientDetail   *OpenAIError
	StatusCode     int
	Metadata       json.RawMessage
}

// Unwrap enables errors.Is / errors.As to work with NewAPIError by exposing the underlying error.
func (e *NewAPIError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *NewAPIError) GetErrorCode() ErrorCode {
	if e == nil {
		return ""
	}
	return e.errorCode
}

func (e *NewAPIError) GetErrorType() ErrorType {
	if e == nil {
		return ""
	}
	return e.errorType
}

func (e *NewAPIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		// fallback message when underlying error is missing
		return string(e.errorCode)
	}
	return e.Err.Error()
}

func (e *NewAPIError) ErrorWithStatusCode() string {
	if e == nil {
		return ""
	}
	msg := e.Error()
	if e.StatusCode == 0 {
		return msg
	}
	if msg == "" {
		return fmt.Sprintf("status_code=%d", e.StatusCode)
	}
	return fmt.Sprintf("status_code=%d, %s", e.StatusCode, msg)
}

// MaskSensitiveError masks the upstream addresses of the channel that produced
// the error in the error text; see kitutil.MaskSensitiveInfo.
func (e *NewAPIError) MaskSensitiveError(upstreamURLs ...string) string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return string(e.errorCode)
	}
	return e.publicMessage(e.Err.Error(), upstreamURLs)
}

func (e *NewAPIError) publicMessage(message string, upstreamURLs []string) string {
	if kitutil.IsNetworkError(e.Err) || kitutil.PublicErrorText(message) != message {
		return kitutil.NetworkErrorMessage
	}
	// Providers can put the address and port in separate metadata fields.
	// WithOpenAIError also includes that metadata in the formatted message.
	if len(e.Metadata) != 0 {
		var detail any
		if kitutil.Unmarshal(e.Metadata, &detail) != nil || containsNetworkErrorDetail(detail) {
			return kitutil.NetworkErrorMessage
		}
	}
	// Only locally constructed errors can opt out of upstream address masking.
	if e.localError && e.errorCode == ErrorCodeCountTokenFailed {
		return message
	}
	return kitutil.MaskSensitiveInfo(message, upstreamURLs...)
}

func containsNetworkErrorDetail(detail any) bool {
	switch value := detail.(type) {
	case string:
		return kitutil.PublicErrorText(value) != value
	case []any:
		for _, item := range value {
			if containsNetworkErrorDetail(item) {
				return true
			}
		}
	case map[string]any:
		for key, item := range value {
			switch strings.ToLower(key) {
			case "ip", "hostname", "host", "address", "port":
				return true
			}
			if containsNetworkErrorDetail(item) {
				return true
			}
		}
	}
	return false
}

func (e *NewAPIError) MaskSensitiveErrorWithStatusCode(upstreamURLs ...string) string {
	if e == nil {
		return ""
	}
	msg := e.MaskSensitiveError(upstreamURLs...)
	if e.StatusCode == 0 {
		return msg
	}
	if msg == "" {
		return fmt.Sprintf("status_code=%d", e.StatusCode)
	}
	return fmt.Sprintf("status_code=%d, %s", e.StatusCode, msg)
}

func (e *NewAPIError) SetMessage(message string) {
	e.Err = errors.New(message)
}

func unsafePublicErrorField(value string, upstreamURLs []string) bool {
	return kitutil.PublicErrorText(value) != value || kitutil.MaskSensitiveInfo(value, upstreamURLs...) != value
}

// ToOpenAIError masks the upstream addresses in the message; pass those of the
// channel that produced the error, or none when no channel did.
func (e *NewAPIError) ToOpenAIError(upstreamURLs ...string) OpenAIError {
	var result OpenAIError
	switch e.errorType {
	case ErrorTypeOpenAIError:
		if openAIError, ok := e.RelayError.(OpenAIError); ok {
			result = openAIError
		}
	case ErrorTypeClaudeError:
		if claudeError, ok := e.RelayError.(ClaudeError); ok {
			result = OpenAIError{
				Message: e.Error(),
				Type:    claudeError.Type,
				Param:   "",
				Code:    e.errorCode,
			}
		}
	default:
		result = OpenAIError{
			Message: e.Error(),
			Type:    string(e.errorType),
			Param:   "",
			Code:    e.errorCode,
		}
	}
	result.Message = e.publicMessage(result.Message, upstreamURLs)
	if result.Message == kitutil.NetworkErrorMessage {
		result.Metadata = nil
		result.Param = ""
	}
	if unsafePublicErrorField(result.Param, upstreamURLs) {
		result.Param = ""
	}
	if unsafePublicErrorField(result.Type, upstreamURLs) {
		result.Type = string(ErrorTypeUpstreamError)
	}
	if code := fmt.Sprint(result.Code); unsafePublicErrorField(code, upstreamURLs) || containsNetworkErrorDetail(result.Code) {
		result.Code = ErrorCodeBadResponseStatusCode
	}
	if result.Message == "" {
		result.Message = string(e.errorType)
	}
	return result
}

// ToClaudeError masks the upstream addresses like ToOpenAIError.
func (e *NewAPIError) ToClaudeError(upstreamURLs ...string) ClaudeError {
	var result ClaudeError
	switch e.errorType {
	case ErrorTypeOpenAIError:
		if openAIError, ok := e.RelayError.(OpenAIError); ok {
			var code string
			if openAIError.Code != nil {
				code = fmt.Sprint(openAIError.Code)
			}
			result = ClaudeError{
				Message: e.Error(),
				Type:    cmp.Or(code, openAIError.Type),
			}
			if containsNetworkErrorDetail(openAIError.Code) {
				result.Type = string(ErrorTypeUpstreamError)
			}
		}
	case ErrorTypeClaudeError:
		if claudeError, ok := e.RelayError.(ClaudeError); ok {
			result = claudeError
		}
	default:
		result = ClaudeError{
			Message: e.Error(),
			Type:    string(e.errorType),
		}
	}
	result.Message = e.publicMessage(result.Message, upstreamURLs)
	if unsafePublicErrorField(result.Type, upstreamURLs) {
		result.Type = string(ErrorTypeUpstreamError)
	}
	if result.Message == "" {
		result.Message = string(e.errorType)
	}
	return result
}

type NewAPIErrorOptions func(*NewAPIError)

func NewError(err error, errorCode ErrorCode, ops ...NewAPIErrorOptions) *NewAPIError {
	var newErr *NewAPIError
	// 保留深层传递的 new err
	if errors.As(err, &newErr) {
		for _, op := range ops {
			op(newErr)
		}
		return newErr
	}
	e := &NewAPIError{
		Err:        err,
		RelayError: nil,
		errorType:  ErrorTypeNewAPIError,
		StatusCode: http.StatusInternalServerError,
		errorCode:  errorCode,
		localError: true,
	}
	for _, op := range ops {
		op(e)
	}
	return e
}

func NewOpenAIError(err error, errorCode ErrorCode, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	var newErr *NewAPIError
	// 保留深层传递的 new err
	if errors.As(err, &newErr) {
		if newErr.RelayError == nil {
			openaiError := OpenAIError{
				Message: newErr.Error(),
				Type:    string(errorCode),
				Code:    errorCode,
			}
			newErr.RelayError = openaiError
		}
		for _, op := range ops {
			op(newErr)
		}
		return newErr
	}
	openaiError := OpenAIError{
		Message: err.Error(),
		Type:    string(errorCode),
		Code:    errorCode,
	}
	e := WithOpenAIError(openaiError, statusCode, ops...)
	e.localError = true
	return e
}

func InitOpenAIError(errorCode ErrorCode, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	openaiError := OpenAIError{
		Type: string(errorCode),
		Code: errorCode,
	}
	e := WithOpenAIError(openaiError, statusCode, ops...)
	e.localError = true
	return e
}

func NewErrorWithStatusCode(err error, errorCode ErrorCode, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	e := &NewAPIError{
		Err: err,
		RelayError: OpenAIError{
			Message: err.Error(),
			Type:    string(errorCode),
		},
		errorType:  ErrorTypeNewAPIError,
		StatusCode: statusCode,
		errorCode:  errorCode,
		localError: true,
	}
	for _, op := range ops {
		op(e)
	}

	return e
}

func WithOpenAIError(openAIError OpenAIError, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	code, ok := openAIError.Code.(string)
	if !ok {
		if openAIError.Code != nil {
			code = fmt.Sprintf("%v", openAIError.Code)
		} else {
			code = "unknown_error"
		}
	}
	if openAIError.Type == "" {
		openAIError.Type = "upstream_error"
	}
	e := &NewAPIError{
		RelayError: openAIError,
		errorType:  ErrorTypeOpenAIError,
		StatusCode: statusCode,
		Err:        errors.New(openAIError.Message),
		errorCode:  ErrorCode(code),
	}
	// OpenRouter
	if len(openAIError.Metadata) > 0 {
		openAIError.Message = fmt.Sprintf("%s (%s)", openAIError.Message, openAIError.Metadata)
		e.Metadata = openAIError.Metadata
		e.RelayError = openAIError
		e.Err = errors.New(openAIError.Message)
	}
	for _, op := range ops {
		op(e)
	}
	return e
}

func WithClaudeError(claudeError ClaudeError, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	if claudeError.Type == "" {
		claudeError.Type = "upstream_error"
	}
	e := &NewAPIError{
		RelayError: claudeError,
		errorType:  ErrorTypeClaudeError,
		StatusCode: statusCode,
		Err:        errors.New(claudeError.Message),
		errorCode:  ErrorCode(claudeError.Type),
	}
	for _, op := range ops {
		op(e)
	}
	return e
}

func IsChannelError(err *NewAPIError) bool {
	if err == nil {
		return false
	}
	return err.localError && strings.HasPrefix(string(err.errorCode), "channel:")
}

func IsSkipRetryError(err *NewAPIError) bool {
	if err == nil {
		return false
	}

	return err.skipRetry
}

// ErrOptionWithClientDetail keeps diagnostics used to render a response
// separate from the failure used by billing, retry and channel policy.
func ErrOptionWithClientDetail(detail OpenAIError) NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.clientDetail = &detail
	}
}

// ForClient selects the final wire error, after policy decisions are complete.
// The regular protocol serializers still apply their public-field filters.
func (e *NewAPIError) ForClient() *NewAPIError {
	if e == nil || e.clientDetail == nil {
		return e
	}
	return WithOpenAIError(*e.clientDetail, e.StatusCode)
}

func ErrOptionWithSkipRetry() NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.skipRetry = true
	}
}

func ErrOptionWithNoRecordErrorLog() NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.recordErrorLog = kitutil.GetPointer(false)
	}
}

// ErrOptionWithErrorCode replaces the code the relay acts on (retries,
// automatic disabling, logs). What an upstream's error tells the client comes
// from its RelayError and stays as it was.
func ErrOptionWithErrorCode(errorCode ErrorCode) NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.errorCode = errorCode
	}
}

func ErrOptionWithStatusCode(statusCode int) NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.StatusCode = statusCode
	}
}

func ErrOptionWithHideErrMsg(replaceStr string) NewAPIErrorOptions {
	return func(e *NewAPIError) {
		if kitutil.Debug.Load() {
			fmt.Printf("ErrOptionWithHideErrMsg: %s, origin error: %s", replaceStr, e.Err)
		}
		e.Err = errors.New(replaceStr)
	}
}

func IsRecordErrorLog(e *NewAPIError) bool {
	if e == nil {
		return false
	}
	if e.recordErrorLog == nil {
		// default to true if not set
		return true
	}
	return *e.recordErrorLog
}
