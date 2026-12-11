/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
package fingerprint

// This file is the wire layer every executor shares: the request a client
// of new-api's public API sends, the response parser, the kept response
// headers, secret redaction, the relayed-usage rule and answer validity.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// ClientCall is a probe request rendered for new-api's public API: the
// request shape the vendors' own SDKs send (never OpenRouter's), the path
// relative to the origin, and the body.
type ClientCall struct {
	// Path is "/v1/chat/completions", "/v1/responses", "/v1/messages",
	// "/v1beta/models/<model>:generateContent" or
	// "/v1beta/models/<model>:streamGenerateContent?alt=sse", the model name
	// path-escaped.
	Path string
	// Body is the JSON payload.
	Body   []byte
	Stream bool
}

// ClientRequest renders req for new-api's public API with the official body
// builders, after ValidateProbeRequest. It never adds an OpenRouter provider
// pin, prompt_cache_key, metadata.user_id, user or safety_identifier: those
// fields feed channel affinity (stickiness would break the substitution-rate
// estimate) or identify the caller.
func ClientRequest(req ProbeRequest) (ClientCall, error) {
	history, err := ValidateProbeRequest(req)
	if err != nil {
		return ClientCall{}, err
	}
	var payload map[string]any
	var path string
	switch req.Protocol {
	case ProtocolOpenAIChat:
		payload, path = chatRequestBody(req, history, false), "/v1/chat/completions"
	case ProtocolOpenAIResponses:
		payload, path = responsesRequestBody(req, history), "/v1/responses"
	case ProtocolAnthropic:
		payload, path = anthropicRequestBody(req, history), "/v1/messages"
	case ProtocolGemini:
		payload, path = geminiRequestBody(req, history), geminiPath(req.Model, req.Stream)
	}
	for key, value := range req.Extra {
		if _, taken := payload[key]; taken {
			return ClientCall{}, fmt.Errorf("fingerprint: extra body member %q is already set", key)
		}
		payload[key] = value
	}
	body, err := common.Marshal(payload)
	if err != nil {
		return ClientCall{}, fmt.Errorf("fingerprint: encode request: %w", err)
	}
	return ClientCall{Path: path, Body: body, Stream: req.Stream}, nil
}

// geminiPath is the generateContent path of model ("models/" prefix
// dropped, path-escaped), streamed as server-sent events when stream is set.
func geminiPath(model string, stream bool) string {
	path := "/v1beta/models/" + url.PathEscape(strings.TrimPrefix(model, "models/"))
	if stream {
		return path + ":streamGenerateContent?alt=sse"
	}
	return path + ":generateContent"
}

// GeminiModelNameValid reports whether name can be sent on the Gemini path,
// whose model name is a URL path segment: after a "models/" prefix is
// dropped, it holds only the characters A-Z, a-z, 0-9, '.', '-' and '_'.
func GeminiModelNameValid(name string) bool {
	return !strings.ContainsFunc(strings.TrimPrefix(name, "models/"), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_')
	})
}

// ValidateProbeRequest checks req independently of any source: a known
// protocol, a model name without spaces or control characters (for Gemini
// only the characters of a URL path segment), message roles, RawHistory as
// a JSON array, at least one message, a finite temperature and named tools.
// It returns the RawHistory items.
func ValidateProbeRequest(req ProbeRequest) ([]common.RawMessage, error) {
	switch req.Protocol {
	case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropic, ProtocolGemini:
	default:
		return nil, fmt.Errorf("fingerprint: unsupported protocol %q", req.Protocol)
	}
	model := req.Model
	if req.Protocol == ProtocolGemini {
		model = strings.TrimPrefix(model, "models/")
	}
	invalidModel := model == "" || len(model) > maxModelLen ||
		strings.ContainsFunc(model, func(r rune) bool { return r <= ' ' || r == 0x7f }) ||
		req.Protocol == ProtocolGemini && !GeminiModelNameValid(req.Model)
	if invalidModel {
		return nil, common.NewMessage("Model name {{model}} is invalid", map[string]any{"model": req.Model})
	}
	for _, m := range req.Messages {
		if m.Role != RoleSystem && m.Role != RoleUser && m.Role != RoleAssistant {
			return nil, fmt.Errorf("fingerprint: unsupported message role %q", m.Role)
		}
	}
	var history []common.RawMessage
	if raw := bytes.TrimSpace(req.RawHistory); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		if err := common.Unmarshal(raw, &history); err != nil {
			return nil, fmt.Errorf("fingerprint: RawHistory must be a JSON array: %w", err)
		}
	}
	if len(req.Messages) == 0 && len(history) == 0 {
		return nil, errors.New("fingerprint: the request has no messages")
	}
	if t := req.Params.Temperature; t != nil && (math.IsNaN(*t) || math.IsInf(*t, 0)) {
		return nil, errors.New("fingerprint: temperature must be a finite number")
	}
	for _, tool := range req.Tools {
		if tool.Name == "" {
			return nil, errors.New("fingerprint: a tool has no name")
		}
	}
	for name := range req.Headers {
		if !slices.Contains(probeHeaderAllowed, strings.ToLower(name)) {
			return nil, fmt.Errorf("fingerprint: request header %q is not allowed", name)
		}
	}
	return history, nil
}

// writeTrace records when a request was completely written to the
// connection: the origin of TTFT and latency, and the proof that the
// upstream may have generated (and billed) an answer.
type writeTrace struct {
	at atomic.Pointer[time.Time]
	// onWrote, when set, is called with the stored time.
	onWrote func(time.Time)
}

// context returns ctx with the trace hook installed.
func (w *writeTrace) context(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err != nil {
				return
			}
			now := time.Now()
			w.at.Store(&now)
			if w.onWrote != nil {
				w.onWrote(now)
			}
		},
	})
}

// written reports whether the whole request was written.
func (w *writeTrace) written() bool {
	return w.at.Load() != nil
}

// start is the time the request was written, or fallback (the time just
// before the request was sent) when the hook did not fire.
func (w *writeTrace) start(fallback time.Time) time.Time {
	if at := w.at.Load(); at != nil {
		return *at
	}
	return fallback
}

// ResponseMeta describes the response ReadResponse parses.
type ResponseMeta struct {
	Protocol Protocol
	// Stream is whether the request asked for a stream.
	Stream bool
	Status int
	// Header decides stream parsing (Content-Type) and fills the kept headers.
	Header http.Header
	// Start is the origin of TTFT and Latency: when the request was written.
	Start time.Time
}

// ReadResponse reads at most MaxResponseBody bytes of body and parses them:
// as an event stream when the request asked for one, the status is 2xx and
// the Content-Type is text/event-stream, else as a JSON body, with the error
// envelope of a non-2xx status in Error. Latency runs from meta.Start to the
// end of the body and RequestSent is set. The error contract is
// ProbeExecutor's: ErrResponseTooLarge, ErrMalformedResponse,
// ErrIncompleteResponse or a read error, with whatever was received in the
// returned response.
func ReadResponse(body io.Reader, meta ResponseMeta) (ProbeResponse, error) {
	out := ProbeResponse{Status: meta.Status, Headers: KeepHeaders(meta.Header), RequestSent: true}
	success := meta.Status >= 200 && meta.Status < 300
	mediaType, _, _ := strings.Cut(meta.Header.Get("Content-Type"), ";")
	var err error
	if meta.Stream && success && strings.EqualFold(strings.TrimSpace(mediaType), "text/event-stream") {
		err = readStream(body, meta.Protocol, meta.Start, &out)
	} else {
		err = readBody(body, meta.Protocol, success, &out)
	}
	out.Latency = time.Since(meta.Start)
	return out, err
}

// KeepHeaders returns the whitelisted response headers with lower-case
// names: keptResponseHeaders and any "x-*-trace-id", at most maxKeptHeaders
// of them, each value bounded.
func KeepHeaders(h http.Header) map[string]string {
	kept := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(h)) {
		values := h[name]
		lower := strings.ToLower(name)
		traceID := strings.HasPrefix(lower, "x-") && strings.HasSuffix(lower, "-trace-id") && len(lower) > len("x--trace-id")
		if !traceID && !slices.Contains(keptResponseHeaders, lower) {
			continue
		}
		if len(kept) >= maxKeptHeaders {
			break
		}
		kept[lower] = boundText(strings.Join(values, ", "), maxHeaderValueLen)
	}
	return kept
}

// Redactor removes secrets (API keys, tokens) from everything an executor
// returns. Secrets shorter than 8 bytes are ignored, since replacing them
// would mangle ordinary text.
type Redactor struct {
	secrets []string
}

// NewRedactor returns a redactor of secrets.
func NewRedactor(secrets ...string) Redactor {
	var kept []string
	for _, secret := range secrets {
		if len(secret) >= minAPIKeyLen && !slices.Contains(kept, secret) {
			kept = append(kept, secret)
		}
	}
	// Longest first, so a secret that contains another is replaced whole.
	slices.SortStableFunc(kept, func(a, b string) int { return len(b) - len(a) })
	return Redactor{secrets: kept}
}

// String replaces each secret in s with "***".
func (r Redactor) String(s string) string {
	for _, secret := range r.secrets {
		if strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	return s
}

// Response removes the secrets from everything a response carries, should
// the upstream echo them: the body, text, kept headers, stream events,
// signatures and error envelope.
func (r Redactor) Response(out *ProbeResponse) {
	if len(r.secrets) == 0 {
		return
	}
	for _, secret := range r.secrets {
		if bytes.Contains(out.Body, []byte(secret)) {
			out.Body = bytes.ReplaceAll(out.Body, []byte(secret), []byte("***"))
		}
	}
	out.Text = r.String(out.Text)
	for name, value := range out.Headers {
		out.Headers[name] = r.String(value)
	}
	for i := range out.SSEEvents {
		out.SSEEvents[i].Data = r.String(out.SSEEvents[i].Data)
	}
	for i := range out.Signatures {
		out.Signatures[i] = r.String(out.Signatures[i])
	}
	if out.Error != nil {
		out.Error.Type = r.String(out.Error.Type)
		out.Error.Code = r.String(out.Error.Code)
		out.Error.Param = r.String(out.Error.Param)
		out.Error.Message = r.String(out.Error.Message)
		out.Error.Raw = r.String(out.Error.Raw)
	}
}

// Error returns err, or a redacted copy when its text contains a secret.
// The copy matches its cause in errors.Is, and a *common.Message cause is
// kept as a redacted copy that errors.As finds.
func (r Redactor) Error(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if msg == r.String(msg) {
		return err
	}
	redacted := &redactedError{msg: r.String(msg), cause: err}
	var message *common.Message
	if errors.As(err, &message) {
		redacted.message = &common.Message{Key: r.String(message.Key)}
		if len(message.Params) > 0 {
			redacted.message.Params = make(map[string]any, len(message.Params))
			for name, value := range message.Params {
				if text := fmt.Sprint(value); text != r.String(text) {
					value = r.String(text)
				}
				redacted.message.Params[name] = value
			}
		}
	}
	return redacted
}

// redactedError carries an error message with the secrets removed. It
// matches its cause in errors.Is (so context.Canceled and the sentinel
// errors stay testable) but does not unwrap to it, since the cause's text
// holds a secret. A *common.Message cause (a request the executor refused)
// is kept as a redacted copy, which errors.As finds, so callers still see
// the refusal for what it is.
type redactedError struct {
	msg     string
	cause   error
	message *common.Message
}

func (r *redactedError) Error() string        { return r.msg }
func (r *redactedError) Is(target error) bool { return errors.Is(r.cause, target) }

// As sets a **common.Message target to the redacted copy of the cause's
// message.
func (r *redactedError) As(target any) bool {
	m, ok := target.(**common.Message)
	if !ok || r.message == nil {
		return false
	}
	*m = r.message
	return true
}

// NormalizeRelayedUsage applies the usage_missing rule to a response relayed
// by new-api (the end-to-end and channel executors; never a reference):
// usage of 0 input and 0 output tokens without cached or reasoning tokens is
// not a real zero but missing usage, since new-api reports such zeros for
// every client format when an upstream omits usage. A non-streamed 0/0 is
// always cleared; a streamed one only next to a non-empty answer (an empty
// streamed answer is invalid anyway). stream is whether the request asked
// for a stream. It reports whether it cleared the counts, and sets
// UsageZeroed when it did.
func NormalizeRelayedUsage(out *ProbeResponse, stream bool) bool {
	u := out.Usage
	zero := u.Input != nil && u.Output != nil && *u.Input == 0 && *u.Output == 0 &&
		(u.Cached == nil || *u.Cached == 0) && (u.Reasoning == nil || *u.Reasoning == 0)
	if !zero || (stream && strings.TrimSpace(out.Text) == "") {
		return false
	}
	out.Usage = ProbeUsage{}
	out.UsageZeroed = true
	return true
}

// Reasons AnswerText gives for an answer that cannot be scored.
const (
	// AnswerInvalidError: a Go error, or an error envelope in a 2xx answer.
	AnswerInvalidError = "error"
	// AnswerInvalidStatus: a non-2xx status.
	AnswerInvalidStatus = "status"
	// AnswerInvalidFinishLength and the other finish reasons: the answer did
	// not end normally (an answer cut at the output limit is invalid).
	AnswerInvalidFinishLength        = "finish_length"
	AnswerInvalidFinishContentFilter = "finish_content_filter"
	AnswerInvalidFinishError         = "finish_error"
	AnswerInvalidFinishToolCalls     = "finish_tool_calls"
	// AnswerInvalidEmpty: the visible text is empty or whitespace.
	AnswerInvalidEmpty = "empty"
)

// AnswerText is the scoreable text of an answer, trimmed, with an empty
// reason; for an answer that cannot be scored it is "" with one of the
// AnswerInvalid* reasons. Empty answers are invalid, never a category.
func AnswerText(resp ProbeResponse, err error) (text string, invalid string) {
	switch {
	case err != nil:
		return "", AnswerInvalidError
	case resp.Status < 200 || resp.Status >= 300:
		return "", AnswerInvalidStatus
	case resp.Error != nil:
		return "", AnswerInvalidError
	}
	switch resp.FinishReason {
	case FinishLength:
		return "", AnswerInvalidFinishLength
	case FinishContentFilter:
		return "", AnswerInvalidFinishContentFilter
	case FinishError:
		return "", AnswerInvalidFinishError
	case FinishToolCalls:
		return "", AnswerInvalidFinishToolCalls
	}
	text = strings.TrimSpace(resp.Text)
	if text == "" {
		return "", AnswerInvalidEmpty
	}
	return text, ""
}
