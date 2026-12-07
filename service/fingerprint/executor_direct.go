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
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
)

// Source types of a reference source (FpReference.SourceType).
const (
	SourceTypeOfficial   = "official"
	SourceTypeOpenRouter = "openrouter"
)

// Vendors of a reference source (FpReference.Vendor).
const (
	VendorOpenAI    = "openai"
	VendorAnthropic = "anthropic"
	VendorGoogle    = "google"
)

const (
	openRouterHost   = "openrouter.ai"
	anthropicVersion = "2023-06-01"

	minAPIKeyLen      = 8
	maxAPIKeyLen      = 1024
	maxModelLen       = 200
	maxKeptHeaders    = 32
	maxHeaderValueLen = 256
	maxErrorTextLen   = 2048
)

// officialHosts is the API host of each vendor's own platform.
var officialHosts = map[string]string{
	VendorOpenAI:    "api.openai.com",
	VendorAnthropic: "api.anthropic.com",
	VendorGoogle:    "generativelanguage.googleapis.com",
}

// openRouterProviders is the OpenRouter provider slug of each vendor's
// first-party endpoint; an OpenRouter source must pin it.
var openRouterProviders = map[string]string{
	VendorOpenAI:    "openai",
	VendorAnthropic: "anthropic",
	VendorGoogle:    "google-ai-studio",
}

// keptResponseHeaders are the response headers ProbeResponse.Headers keeps,
// besides any "x-*-trace-id".
var keptResponseHeaders = []string{
	"x-request-id", "request-id", "x-generation-id", "server", "via", "cf-ray", "x-openrouter-error-origin",
}

// DirectConfig is a reference source called directly: a vendor's official
// API or OpenRouter pinned to the vendor's first-party provider. The API
// key lives only in memory; it is never marshalled or printed.
type DirectConfig struct {
	SourceType string `json:"source_type"`
	Vendor     string `json:"vendor"`
	// BaseURL is empty (the default origin) or the https origin of the
	// source: the vendor's official API host, or openrouter.ai.
	BaseURL      string   `json:"base_url"`
	APIKey       string   `json:"-"`
	ProviderOnly []string `json:"provider_only,omitempty"`
}

// Format prints the configuration with the API key masked, for every verb.
func (c DirectConfig) Format(f fmt.State, _ rune) {
	key := ""
	if c.APIKey != "" {
		key = "***"
	}
	text := fmt.Sprintf("{SourceType:%s Vendor:%s BaseURL:%s APIKey:%s ProviderOnly:%s}",
		c.SourceType, c.Vendor, c.BaseURL, key, strings.Join(c.ProviderOnly, ","))
	if c.APIKey != "" {
		// An unvalidated config may carry the key in another field too.
		text = strings.ReplaceAll(text, c.APIKey, "***")
	}
	_, _ = io.WriteString(f, text)
}

// DefaultBaseURL is the origin of a source type and vendor, or "" for an
// unknown combination.
func DefaultBaseURL(sourceType, vendor string) string {
	host, ok := officialHosts[vendor]
	if !ok {
		return ""
	}
	switch sourceType {
	case SourceTypeOfficial:
		return "https://" + host
	case SourceTypeOpenRouter:
		return "https://" + openRouterHost
	}
	return ""
}

// DefaultProviderOnly is the OpenRouter provider pin of a vendor, or nil for
// an unknown vendor.
func DefaultProviderOnly(vendor string) []string {
	if slug, ok := openRouterProviders[vendor]; ok {
		return []string{slug}
	}
	return nil
}

// ProtocolAvailable reports whether a source serves a protocol: official
// OpenAI serves chat and Responses, official Anthropic its messages API,
// official Google generateContent, and OpenRouter chat, Responses and
// messages for every vendor (it has no native Gemini endpoint).
func ProtocolAvailable(sourceType, vendor string, p Protocol) bool {
	if _, ok := officialHosts[vendor]; !ok {
		return false
	}
	switch sourceType {
	case SourceTypeOpenRouter:
		return p == ProtocolOpenAIChat || p == ProtocolOpenAIResponses || p == ProtocolAnthropic
	case SourceTypeOfficial:
		switch vendor {
		case VendorOpenAI:
			return p == ProtocolOpenAIChat || p == ProtocolOpenAIResponses
		case VendorAnthropic:
			return p == ProtocolAnthropic
		case VendorGoogle:
			return p == ProtocolGemini
		}
	}
	return false
}

// ValidateDirectConfig checks a direct source: a known source type and
// vendor, an https base URL on the source's own host (port 443, no
// credentials, path, query or fragment), an API key of printable ASCII and,
// for OpenRouter, a provider pin on the vendor's first-party provider. The
// errors are *common.Message and never contain the key.
func ValidateDirectConfig(c DirectConfig) error {
	if c.SourceType != SourceTypeOfficial && c.SourceType != SourceTypeOpenRouter {
		return common.NewMessage("Source type must be official or openrouter")
	}
	officialHost, ok := officialHosts[c.Vendor]
	if !ok {
		return common.NewMessage("Vendor must be openai, anthropic or google")
	}
	host := officialHost
	if c.SourceType == SourceTypeOpenRouter {
		host = openRouterHost
	}
	if c.BaseURL != "" {
		u, err := url.Parse(c.BaseURL)
		if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Host == "" ||
			u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return common.NewMessage("Base URL must be an https origin such as {{example}}, without credentials, path, query or fragment",
				map[string]any{"example": "https://" + host})
		}
		if !strings.EqualFold(u.Hostname(), host) || (u.Port() != "" && u.Port() != "443") {
			return common.NewMessage("Base URL host must be {{host}} for this source", map[string]any{"host": host})
		}
	}
	if c.APIKey == "" {
		return common.NewMessage("API key is required")
	}
	if len(c.APIKey) < minAPIKeyLen || len(c.APIKey) > maxAPIKeyLen ||
		strings.ContainsFunc(c.APIKey, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return common.NewMessage("API key format is invalid")
	}
	if c.SourceType == SourceTypeOfficial {
		if len(c.ProviderOnly) > 0 {
			return common.NewMessage("Provider pinning applies only to OpenRouter sources")
		}
		return nil
	}
	slug := openRouterProviders[c.Vendor]
	if len(c.ProviderOnly) == 0 || slices.ContainsFunc(c.ProviderOnly, func(p string) bool { return p != slug }) {
		return common.NewMessage("OpenRouter sources must pin the provider to {{provider}}", map[string]any{"provider": slug})
	}
	return nil
}

// DirectExecutor sends probe requests straight to a reference source. It is
// safe for concurrent use. It never follows redirects (credential headers
// must not reach another host); a 3xx response is returned as is.
type DirectExecutor struct {
	cfg     DirectConfig
	baseURL string
	client  *http.Client
}

var (
	_ ProbeExecutor = (*DirectExecutor)(nil)
	_ TokenCounter  = (*DirectExecutor)(nil)
)

// NewDirectExecutor validates c and returns an executor that sends through
// client (the caller's SSRF-protected client; it is required).
func NewDirectExecutor(c DirectConfig, client *http.Client) (*DirectExecutor, error) {
	if err := ValidateDirectConfig(c); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("fingerprint: NewDirectExecutor needs an HTTP client")
	}
	scoped := *client
	scoped.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.ProviderOnly = slices.Clone(c.ProviderOnly)
	return &DirectExecutor{
		cfg:     c,
		baseURL: DefaultBaseURL(c.SourceType, c.Vendor),
		client:  &scoped,
	}, nil
}

// Format prints the executor's source with the API key masked (a value
// receiver, so a copy of the executor is masked too).
func (e DirectExecutor) Format(f fmt.State, verb rune) {
	_, _ = fmt.Fprint(f, "DirectExecutor")
	e.cfg.Format(f, verb)
}

// DefaultProbeTimeout bounds a request of a DirectExecutor whose context
// has no deadline. The production HTTP client (the strict protected fetch
// client) has no fixed timeout, because a non-streamed generation sends its
// response headers only when it is done; callers set the deadline that
// fits each request.
const DefaultProbeTimeout = 120 * time.Second

// withDefaultDeadline returns ctx, bounded by DefaultProbeTimeout when it
// has no deadline yet.
func withDefaultDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, DefaultProbeTimeout)
}

// Do sends req and returns the response; see ProbeExecutor for the error
// contract. The per-request timeout comes from ctx, or is
// DefaultProbeTimeout when ctx has no deadline.
func (e *DirectExecutor) Do(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	ctx, cancel := withDefaultDeadline(ctx)
	defer cancel()
	out, err := e.do(ctx, req)
	e.redactResponse(&out)
	return out, e.scrub(err)
}

func (e *DirectExecutor) do(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	history, err := e.checkRequest(req)
	if err != nil {
		return ProbeResponse{}, err
	}
	openRouter := e.cfg.SourceType == SourceTypeOpenRouter
	var payload map[string]any
	endpoint := e.baseURL
	if openRouter {
		endpoint += "/api"
	}
	switch req.Protocol {
	case ProtocolOpenAIChat:
		payload = chatRequestBody(req, history, openRouter)
		endpoint += "/v1/chat/completions"
	case ProtocolOpenAIResponses:
		payload = responsesRequestBody(req, history)
		endpoint += "/v1/responses"
	case ProtocolAnthropic:
		payload = anthropicRequestBody(req, history)
		endpoint += "/v1/messages"
	case ProtocolGemini:
		payload = geminiRequestBody(req, history)
		endpoint += "/v1beta/models/" + url.PathEscape(strings.TrimPrefix(req.Model, "models/"))
		if req.Stream {
			endpoint += ":streamGenerateContent?alt=sse"
		} else {
			endpoint += ":generateContent"
		}
	}
	if openRouter {
		payload["provider"] = map[string]any{"only": e.cfg.ProviderOnly, "allow_fallbacks": false}
	}

	// A request that was written may have been answered and billed even
	// when the response never arrives (a dropped connection, a deadline, a
	// cancelled run), so the caller charges it.
	var written atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				written.Store(true)
			}
		},
	})
	start := time.Now()
	resp, err := e.post(ctx, endpoint, payload, req.Stream)
	if err != nil {
		return ProbeResponse{RequestSent: written.Load()}, err
	}
	defer resp.Body.Close()

	out := ProbeResponse{Status: resp.StatusCode, Headers: keepHeaders(resp.Header), RequestSent: true}
	success := resp.StatusCode >= 200 && resp.StatusCode < 300
	mediaType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	if req.Stream && success && strings.EqualFold(strings.TrimSpace(mediaType), "text/event-stream") {
		err = readStream(resp.Body, req.Protocol, start, &out)
	} else {
		err = readBody(resp.Body, req.Protocol, success, &out)
	}
	out.Latency = time.Since(start)
	return out, err
}

// CountInputTokens counts the input tokens of req's messages, history and
// tools with the free Responses counting endpoint. Only official OpenAI
// sources have one; others return ErrCountUnsupported. A non-2xx answer is
// returned as *UpstreamError (for example a rejected encrypted reasoning
// item during signature replay).
func (e *DirectExecutor) CountInputTokens(ctx context.Context, req ProbeRequest) (int, error) {
	ctx, cancel := withDefaultDeadline(ctx)
	defer cancel()
	n, err := e.countInputTokens(ctx, req)
	return n, e.scrub(err)
}

func (e *DirectExecutor) countInputTokens(ctx context.Context, req ProbeRequest) (int, error) {
	if e.cfg.SourceType != SourceTypeOfficial || e.cfg.Vendor != VendorOpenAI {
		return 0, ErrCountUnsupported
	}
	history, err := e.checkRequest(req)
	if err != nil {
		return 0, err
	}
	// The counting endpoint rejects parameters it does not know (store,
	// max_output_tokens, ...), so send only what changes the count.
	payload := map[string]any{"model": req.Model, "input": responsesInput(req, history)}
	if len(req.Tools) > 0 {
		payload["tools"] = responsesTools(req.Tools)
	}
	if req.Params.ReasoningEffort != "" {
		payload["reasoning"] = map[string]any{"effort": req.Params.ReasoningEffort}
	}
	resp, err := e.post(ctx, e.baseURL+"/v1/responses/input_tokens", payload, false)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	body, truncated, err := readLimited(resp.Body)
	if err != nil {
		return 0, fmt.Errorf("fingerprint: read count response: %w", err)
	}
	if truncated {
		return 0, ErrResponseTooLarge
	}
	body = bytes.TrimSpace(body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		upstreamErr := parseUpstreamError(resp.StatusCode, body)
		upstreamErr.Message = e.redact(upstreamErr.Message)
		upstreamErr.Raw = e.redact(upstreamErr.Raw)
		return 0, upstreamErr
	}
	var counted struct {
		InputTokens jsonCount `json:"input_tokens"`
	}
	if err := common.Unmarshal(body, &counted); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrMalformedResponse, err)
	}
	if !counted.InputTokens.ok {
		return 0, fmt.Errorf("%w: no input_tokens", ErrMalformedResponse)
	}
	return counted.InputTokens.n, nil
}

// checkRequest validates req for this source and returns its RawHistory items.
func (e *DirectExecutor) checkRequest(req ProbeRequest) ([]common.RawMessage, error) {
	if !ProtocolAvailable(e.cfg.SourceType, e.cfg.Vendor, req.Protocol) {
		return nil, common.NewMessage("Protocol {{protocol}} is not available for this source",
			map[string]any{"protocol": string(req.Protocol)})
	}
	model := req.Model
	if req.Protocol == ProtocolGemini {
		model = strings.TrimPrefix(model, "models/")
	}
	invalidModel := model == "" || len(model) > maxModelLen ||
		strings.ContainsFunc(model, func(r rune) bool { return r <= ' ' || r == 0x7f })
	if req.Protocol == ProtocolGemini {
		// The Gemini model name is a URL path segment.
		invalidModel = invalidModel || strings.ContainsFunc(model, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_')
		})
	}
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
	return history, nil
}

// post sends one JSON request with the source's credentials.
func (e *DirectExecutor) post(ctx context.Context, endpoint string, payload map[string]any, stream bool) (*http.Response, error) {
	body, err := common.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("fingerprint: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("fingerprint: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	switch {
	case e.cfg.SourceType == SourceTypeOfficial && e.cfg.Vendor == VendorAnthropic:
		req.Header.Set("x-api-key", e.cfg.APIKey)
		req.Header.Set("anthropic-version", anthropicVersion)
	case e.cfg.SourceType == SourceTypeOfficial && e.cfg.Vendor == VendorGoogle:
		req.Header.Set("x-goog-api-key", e.cfg.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+e.cfg.APIKey)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fingerprint: send request: %w", err)
	}
	return resp, nil
}

// readLimited reads at most MaxResponseBody bytes and reports whether the
// body was longer.
func readLimited(r io.Reader) ([]byte, bool, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxResponseBody+1))
	if len(body) > MaxResponseBody {
		return body[:MaxResponseBody], true, err
	}
	return body, false, err
}

// readBody reads and parses a whole JSON body.
func readBody(r io.Reader, p Protocol, success bool, out *ProbeResponse) error {
	body, truncated, err := readLimited(r)
	out.Body, out.Truncated = body, truncated
	if err != nil {
		return fmt.Errorf("fingerprint: read response: %w", err)
	}
	out.Envelope = probe.EnvelopeClass(body)
	if truncated {
		return ErrResponseTooLarge
	}
	// OpenRouter pads bodies with whitespace while the upstream works.
	trimmed := bytes.TrimSpace(body)
	if !success {
		out.Error = parseUpstreamError(out.Status, trimmed)
		return nil
	}
	var f responseFacts
	switch p {
	case ProtocolOpenAIChat:
		err = decodeChat(trimmed, &f)
	case ProtocolOpenAIResponses:
		err = decodeResponses(trimmed, &f)
	case ProtocolAnthropic:
		err = decodeAnthropic(trimmed, &f)
	case ProtocolGemini:
		err = decodeGemini(trimmed, &f)
	}
	f.apply(p, out)
	return err
}

// responseFacts collects what a body or a stream says about the answer.
type responseFacts struct {
	text         strings.Builder
	native       string
	toolCall     bool
	usage        ProbeUsage
	signatures   []string
	provider     string
	cost         *float64
	upstreamCost *float64
	upstreamErr  *UpstreamError
	// terminal: the response reached its protocol's end (a whole body, or
	// the end-of-stream marker).
	terminal bool
}

func (f *responseFacts) apply(p Protocol, out *ProbeResponse) {
	out.Text = f.text.String()
	out.NativeFinishReason = f.native
	out.FinishReason = normalizeFinish(p, f.native, f.toolCall)
	out.Usage = f.usage
	out.Signatures = f.signatures
	out.Provider = f.provider
	out.CostUSD = f.cost
	out.UpstreamCostUSD = f.upstreamCost
	if f.upstreamErr != nil {
		f.upstreamErr.Status = out.Status
		out.Error = f.upstreamErr
		if f.native == "" {
			out.FinishReason = FinishError
		}
	}
}

func (f *responseFacts) addSignature(sig string) {
	if sig != "" {
		f.signatures = append(f.signatures, sig)
	}
}

// normalizeFinish maps a protocol finish reason onto the Finish* classes.
func normalizeFinish(p Protocol, native string, toolCall bool) string {
	switch p {
	case ProtocolOpenAIChat:
		switch native {
		case FinishStop, FinishLength, FinishToolCalls, FinishContentFilter, FinishError:
			return native
		case "function_call":
			return FinishToolCalls
		}
	case ProtocolOpenAIResponses:
		switch native {
		case "completed":
			if toolCall {
				return FinishToolCalls
			}
			return FinishStop
		case "max_output_tokens":
			return FinishLength
		case "content_filter":
			return FinishContentFilter
		case "failed":
			return FinishError
		}
	case ProtocolAnthropic:
		switch native {
		case "end_turn", "stop_sequence":
			return FinishStop
		case "max_tokens", "model_context_window_exceeded":
			return FinishLength
		case "tool_use":
			return FinishToolCalls
		case "refusal":
			return FinishContentFilter
		}
	case ProtocolGemini:
		switch native {
		case "STOP":
			if toolCall {
				return FinishToolCalls
			}
			return FinishStop
		case "MAX_TOKENS":
			return FinishLength
		case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "LANGUAGE":
			return FinishContentFilter
		}
	}
	return strings.ToLower(native)
}

// parseUpstreamError reads an error envelope: {"error":{...}} (OpenAI,
// OpenRouter, Gemini), {"type":"error","error":{...}} (Anthropic),
// {"error":"text"} or a non-JSON body (kept as bounded text).
func parseUpstreamError(status int, body []byte) *UpstreamError {
	var env struct {
		Error    common.RawMessage `json:"error"`
		Message  common.RawMessage `json:"message"`
		Metadata *struct {
			Raw common.RawMessage `json:"raw"`
		} `json:"metadata"`
	}
	if err := common.Unmarshal(body, &env); err != nil {
		return &UpstreamError{Status: status, Message: boundText(string(body), maxErrorTextLen)}
	}
	var upstreamErr *UpstreamError
	switch common.GetJsonType(env.Error) {
	case "object":
		upstreamErr = upstreamErrorFromObject(env.Error)
	case "string":
		upstreamErr = &UpstreamError{Message: boundText(stringValue(env.Error), maxErrorTextLen)}
	default:
		upstreamErr = &UpstreamError{Message: boundText(stringValue(env.Message), maxErrorTextLen)}
	}
	if upstreamErr.Raw == "" && env.Metadata != nil {
		upstreamErr.Raw = rawText(env.Metadata.Raw)
	}
	upstreamErr.Status = status
	return upstreamErr
}

// upstreamErrorFromObject reads one error object (the value of "error").
func upstreamErrorFromObject(raw common.RawMessage) *UpstreamError {
	var detail struct {
		Type     common.RawMessage `json:"type"`
		Status   common.RawMessage `json:"status"`
		Code     common.RawMessage `json:"code"`
		Param    common.RawMessage `json:"param"`
		Message  common.RawMessage `json:"message"`
		Metadata *struct {
			Raw common.RawMessage `json:"raw"`
		} `json:"metadata"`
	}
	if err := common.Unmarshal(raw, &detail); err != nil {
		return &UpstreamError{Message: boundText(string(raw), maxErrorTextLen)}
	}
	upstreamErr := &UpstreamError{
		Type:    boundText(stringValue(detail.Type), 128),
		Code:    boundText(scalarText(detail.Code), 128),
		Param:   boundText(stringValue(detail.Param), 128),
		Message: boundText(stringValue(detail.Message), maxErrorTextLen),
	}
	if upstreamErr.Type == "" {
		upstreamErr.Type = boundText(stringValue(detail.Status), 128)
	}
	if detail.Metadata != nil {
		upstreamErr.Raw = rawText(detail.Metadata.Raw)
	}
	return upstreamErr
}

// keepHeaders returns the whitelisted response headers.
func keepHeaders(h http.Header) map[string]string {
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

// redact replaces the API key in s with "***".
func (e *DirectExecutor) redact(s string) string {
	if e.cfg.APIKey == "" || !strings.Contains(s, e.cfg.APIKey) {
		return s
	}
	return strings.ReplaceAll(s, e.cfg.APIKey, "***")
}

// redactResponse removes the API key from everything a response carries,
// should the upstream echo it.
func (e *DirectExecutor) redactResponse(out *ProbeResponse) {
	key := []byte(e.cfg.APIKey)
	if len(key) == 0 {
		return
	}
	if bytes.Contains(out.Body, key) {
		out.Body = bytes.ReplaceAll(out.Body, key, []byte("***"))
	}
	out.Text = e.redact(out.Text)
	for name, value := range out.Headers {
		out.Headers[name] = e.redact(value)
	}
	for i := range out.SSEEvents {
		out.SSEEvents[i].Data = e.redact(out.SSEEvents[i].Data)
	}
	for i := range out.Signatures {
		out.Signatures[i] = e.redact(out.Signatures[i])
	}
	if out.Error != nil {
		out.Error.Message = e.redact(out.Error.Message)
		out.Error.Raw = e.redact(out.Error.Raw)
	}
}

// redactedError carries an error message with the API key removed. It
// matches its cause in errors.Is (so context.Canceled and the sentinel
// errors stay testable) but does not unwrap to it, since the cause's text
// holds the key. A *common.Message cause (a request the executor refused)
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

// scrub returns err, or a redacted copy when its text contains the API key.
func (e *DirectExecutor) scrub(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if msg == e.redact(msg) {
		return err
	}
	redacted := &redactedError{msg: e.redact(msg), cause: err}
	var message *common.Message
	if errors.As(err, &message) {
		redacted.message = &common.Message{Key: e.redact(message.Key)}
		if len(message.Params) > 0 {
			redacted.message.Params = make(map[string]any, len(message.Params))
			for name, value := range message.Params {
				if text := fmt.Sprint(value); text != e.redact(text) {
					value = e.redact(text)
				}
				redacted.message.Params[name] = value
			}
		}
	}
	return redacted
}

// boundText cleans s of NUL bytes and invalid UTF-8 (an upstream body may
// hold either, and MySQL and PostgreSQL refuse to store them) and cuts it to
// at most limit bytes on a rune boundary, ending in "...".
func boundText(s string, limit int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	if len(s) <= limit {
		return s
	}
	cut := limit - len("...")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

// jsonCount is a token count decoded leniently: an integer, an integral
// float ("8.0") or a numeric string. Anything else, null included, leaves
// it unset; it never fails the surrounding decode.
type jsonCount struct {
	n  int
	ok bool
}

func (c *jsonCount) UnmarshalJSON(b []byte) error {
	*c = jsonCount{}
	v, ok := parseJSONNumber(b)
	if ok && v == math.Trunc(v) && math.Abs(v) <= 1<<53 {
		*c = jsonCount{n: int(v), ok: true}
	}
	return nil
}

func (c jsonCount) ptr() *int {
	if !c.ok {
		return nil
	}
	n := c.n
	return &n
}

// jsonNumber is a finite number decoded leniently like jsonCount.
type jsonNumber struct {
	v  float64
	ok bool
}

func (n *jsonNumber) UnmarshalJSON(b []byte) error {
	*n = jsonNumber{}
	if v, ok := parseJSONNumber(b); ok {
		*n = jsonNumber{v: v, ok: true}
	}
	return nil
}

func (n jsonNumber) ptr() *float64 {
	if !n.ok {
		return nil
	}
	v := n.v
	return &v
}

// parseJSONNumber reads a JSON number or a JSON string holding one.
func parseJSONNumber(b []byte) (float64, bool) {
	text := string(bytes.TrimSpace(b))
	if strings.HasPrefix(text, `"`) {
		if err := common.UnmarshalJsonStr(text, &text); err != nil {
			return 0, false
		}
		text = strings.TrimSpace(text)
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// stringValue is the value of a JSON string, or "" for anything else.
func stringValue(raw common.RawMessage) string {
	if common.GetJsonType(raw) != "string" {
		return ""
	}
	var s string
	if common.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// scalarText is a JSON string's value or a number's literal text.
func scalarText(raw common.RawMessage) string {
	switch common.GetJsonType(raw) {
	case "string":
		return stringValue(raw)
	case "number":
		return string(bytes.TrimSpace(raw))
	}
	return ""
}

// rawText is a JSON string's value or the JSON text of any other value,
// bounded for error reports.
func rawText(raw common.RawMessage) string {
	return boundText(common.JsonRawMessageToString(raw), maxErrorTextLen)
}
