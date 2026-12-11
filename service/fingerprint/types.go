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

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
)

// Protocol is the wire protocol a probe request is sent with.
type Protocol string

const (
	ProtocolOpenAIChat      Protocol = "openai_chat"
	ProtocolOpenAIResponses Protocol = "openai_responses"
	ProtocolAnthropic       Protocol = "anthropic"
	ProtocolGemini          Protocol = "gemini"
)

// Probe message roles. A "system" message becomes the protocol's system
// instruction (Anthropic "system", Gemini "systemInstruction").
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

// ProbeMessage is one plain-text conversation turn.
type ProbeMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ProbeTool is a function tool offered to the model (signature probes only).
// Parameters is a JSON Schema object; nil means "no parameters".
type ProbeTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

// ParamsProfile is the request parameter profile of one (model, source)
// pair. Baselines and audits send the same profile. Empty fields are not sent.
type ParamsProfile struct {
	// ReasoningEffort: OpenAI chat "reasoning_effort", OpenRouter chat and
	// Responses "reasoning.effort", Anthropic "output_config.effort", Gemini
	// "generationConfig.thinkingConfig.thinkingLevel".
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// Thinking is the Anthropic "thinking.type" (for example disabled or
	// adaptive); other protocols ignore it.
	Thinking    string   `json:"thinking,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"`
	// OmitTemperature keeps temperature out of the request even when
	// Temperature is set (the source rejects or silently drops it).
	OmitTemperature bool `json:"omit_temperature,omitempty"`
}

// ProbeRequest is one request to a model.
type ProbeRequest struct {
	Protocol Protocol
	Model    string
	Messages []ProbeMessage
	// MaxTokens is the output token limit in the protocol's own field. Zero
	// leaves the field out; a negative value is sent as is, which makes a
	// deliberately invalid request (the L3 error-envelope probe).
	MaxTokens int
	Params    ParamsProfile
	Stream    bool
	Tools     []ProbeTool
	// RawHistory is a JSON array of native protocol items (chat or Anthropic
	// messages, Responses input items, Gemini contents) appended verbatim
	// after Messages, for signature replay. Marshal it with common.Marshal.
	RawHistory common.RawMessage
	// Include is the Responses "include" list (for example
	// "reasoning.encrypted_content"); other protocols ignore it.
	Include []string
	// Extra holds top-level body members added after the built payload
	// (quick checks only: tool_choice, a raw tool list, speed, a thinking
	// object with a budget); a member the builder already set is refused.
	// Headers holds extra request headers: only anthropic-beta is allowed,
	// and only the end-to-end executor sends it. The reference executors
	// refuse a request with either.
	Extra   map[string]any
	Headers map[string]string
}

// probeHeaderAllowed lists the request headers a ProbeRequest may add.
var probeHeaderAllowed = []string{"anthropic-beta"}

// ProbeUsage holds the token counts a response reported; nil means the
// response did not report that count.
type ProbeUsage struct {
	Input     *int `json:"input,omitempty"`
	Output    *int `json:"output,omitempty"`
	Cached    *int `json:"cached,omitempty"`
	Reasoning *int `json:"reasoning,omitempty"`
}

// SSEEvent is one server-sent event of a streamed response. Data is the
// payload with insignificant JSON whitespace removed and bounded to
// MaxSSEEventData bytes (long string values are shortened first).
type SSEEvent struct {
	Name string `json:"name"`
	Data string `json:"data"`
}

// MaxSSEEventData bounds SSEEvent.Data.
const MaxSSEEventData = 4 << 10

// MaxResponseBody bounds the bytes read from one response (a JSON body or
// a whole event stream).
const MaxResponseBody = 2 << 20

// Normalized finish reasons (ProbeResponse.FinishReason). A protocol value
// outside these classes is kept lower-cased.
const (
	FinishStop          = "stop"
	FinishLength        = "length"
	FinishToolCalls     = "tool_calls"
	FinishContentFilter = "content_filter"
	FinishError         = "error"
)

// UpstreamError is the error envelope of a response. Type is the error
// type or status word (OpenAI/Anthropic "type", Gemini "status"), Code the
// error code (numeric codes as decimal text), Param the request parameter
// the error names (OpenAI "param") and Raw the original provider error a
// router forwarded (OpenRouter "metadata.raw"). The texts are bounded,
// valid UTF-8 without NUL bytes (so they can be stored in any database) and
// never contain the API key.
type UpstreamError struct {
	Status  int    `json:"status"`
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
	Param   string `json:"param,omitempty"`
	Message string `json:"message,omitempty"`
	Raw     string `json:"raw,omitempty"`
}

func (e *UpstreamError) Error() string {
	text := "upstream returned HTTP " + strconv.Itoa(e.Status)
	if e.Code != "" {
		text += " (" + e.Code + ")"
	} else if e.Type != "" {
		text += " (" + e.Type + ")"
	}
	if e.Message != "" {
		text += ": " + e.Message
	}
	return text
}

// ProbeResponse is a response with the metadata the audit layers use.
type ProbeResponse struct {
	// Status is the HTTP status. A non-2xx status is not a Go error: Error
	// then holds the parsed error envelope.
	Status int
	// Headers keeps only whitelisted response headers (lower-case names).
	Headers map[string]string
	// Body is the raw body (the raw event stream for a streamed response),
	// at most MaxResponseBody bytes.
	Body      []byte
	Truncated bool
	SSEEvents []SSEEvent
	// Text is the visible answer text (no reasoning or thinking text).
	Text string
	// FinishReason is the normalized finish reason (Finish* constants);
	// NativeFinishReason is the protocol's own value.
	FinishReason       string
	NativeFinishReason string
	Usage              ProbeUsage
	// UsageZeroed reports that a response relayed by new-api reported 0/0
	// usage and NormalizeRelayedUsage cleared it to "not reported": the
	// upstream reported zeros rather than omitting usage.
	UsageZeroed bool
	// Signatures are the opaque reasoning signatures in response order:
	// Anthropic thinking signatures, Responses reasoning encrypted_content,
	// OpenRouter reasoning_details signature or data, Gemini thoughtSignature.
	// Router suffixes are kept as received.
	Signatures []string
	// TTFT is the time until the first stream event carrying generated
	// content (text, reasoning, tool call or signature), or until the first
	// data event when none carried content; zero for a non-streamed request.
	// Latency is the time until the whole response was read.
	TTFT, Latency time.Duration
	// Envelope is probe.EnvelopeClass of the body, or of the last JSON data
	// event of a stream.
	Envelope string
	// Provider is the router's top-level "provider" field (OpenRouter).
	Provider string
	// CostUSD is the cost the router reported (OpenRouter usage.cost: what it
	// charged the account). UpstreamCostUSD is what the upstream provider
	// charged for a request billed to the account's own provider key
	// (OpenRouter usage.is_byok, with
	// usage.cost_details.upstream_inference_cost or the sum of its input and
	// output parts), which usage.cost leaves out; nil otherwise.
	CostUSD         *float64
	UpstreamCostUSD *float64
	// RequestSent reports that the whole request was written to the
	// connection, so the upstream may have generated (and billed) an answer
	// even when no response arrived.
	RequestSent bool
	// Error is the error envelope of a non-2xx response, or of a 2xx response
	// or stream that delivered an error instead of a result.
	Error *UpstreamError
}

// ProbeExecutor sends probe requests. Do returns a non-nil error only when no
// usable response was obtained: the request was invalid or could not be
// sent, the transport failed or the context ended, the body exceeded
// MaxResponseBody (ErrResponseTooLarge), a 2xx body was not a valid result
// (ErrMalformedResponse) or a 2xx response or stream ended without a
// complete result (ErrIncompleteResponse). The returned ProbeResponse still
// holds whatever was received. Errors never contain the API key.
type ProbeExecutor interface {
	Do(ctx context.Context, req ProbeRequest) (ProbeResponse, error)
}

// TokenCounter counts the input tokens of a request without generating. An
// executor whose source has no counting endpoint returns ErrCountUnsupported;
// a non-2xx answer is returned as *UpstreamError.
type TokenCounter interface {
	CountInputTokens(ctx context.Context, req ProbeRequest) (int, error)
}

var (
	// ErrCountUnsupported reports a source without a token counting endpoint.
	ErrCountUnsupported = errors.New("fingerprint: input token counting is not supported by this source")
	// ErrResponseTooLarge reports a body larger than MaxResponseBody.
	ErrResponseTooLarge = errors.New("fingerprint: response body exceeds the size limit")
	// ErrMalformedResponse reports a 2xx body that is not a valid result.
	ErrMalformedResponse = errors.New("fingerprint: malformed response body")
	// ErrIncompleteResponse reports a 2xx response or stream that ended
	// without a complete result (cut stream, error event, error envelope).
	ErrIncompleteResponse = errors.New("fingerprint: response ended without a complete result")
)
