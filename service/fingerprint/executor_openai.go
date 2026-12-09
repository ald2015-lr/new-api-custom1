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
	"fmt"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// chatRequestBody builds a chat completions request. Official OpenAI takes
// max_completion_tokens and reasoning_effort; OpenRouter takes max_tokens
// and reasoning.effort (the caller adds its provider pin).
func chatRequestBody(req ProbeRequest, history []common.RawMessage, openRouter bool) map[string]any {
	messages := make([]any, 0, len(req.Messages)+len(history))
	for _, m := range req.Messages {
		messages = append(messages, map[string]any{"role": m.Role, "content": m.Content})
	}
	for _, item := range history {
		messages = append(messages, item)
	}
	body := map[string]any{"model": req.Model, "messages": messages}
	if req.MaxTokens != 0 {
		if openRouter {
			body["max_tokens"] = req.MaxTokens
		} else {
			body["max_completion_tokens"] = req.MaxTokens
		}
	}
	if effort := req.Params.ReasoningEffort; effort != "" {
		if openRouter {
			body["reasoning"] = map[string]any{"effort": effort}
		} else {
			body["reasoning_effort"] = effort
		}
	}
	if t := req.Params.Temperature; t != nil && !req.Params.OmitTemperature {
		body["temperature"] = *t
	}
	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			fn := map[string]any{"name": tool.Name}
			if tool.Description != "" {
				fn["description"] = tool.Description
			}
			if tool.Parameters != nil {
				fn["parameters"] = tool.Parameters
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		body["tools"] = tools
	}
	if req.Stream {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	return body
}

// responsesInput is the Responses "input": the messages, then RawHistory.
func responsesInput(req ProbeRequest, history []common.RawMessage) []any {
	input := make([]any, 0, len(req.Messages)+len(history))
	for _, m := range req.Messages {
		input = append(input, map[string]any{"role": m.Role, "content": m.Content})
	}
	for _, item := range history {
		input = append(input, item)
	}
	return input
}

// responsesTools are function tools in the Responses shape.
func responsesTools(probeTools []ProbeTool) []any {
	tools := make([]any, 0, len(probeTools))
	for _, tool := range probeTools {
		fn := map[string]any{"type": "function", "name": tool.Name}
		if tool.Description != "" {
			fn["description"] = tool.Description
		}
		if tool.Parameters != nil {
			fn["parameters"] = tool.Parameters
		}
		tools = append(tools, fn)
	}
	return tools
}

// responsesRequestBody builds a Responses request; it never stores the
// response upstream.
func responsesRequestBody(req ProbeRequest, history []common.RawMessage) map[string]any {
	body := map[string]any{"model": req.Model, "input": responsesInput(req, history), "store": false}
	if req.MaxTokens != 0 {
		body["max_output_tokens"] = req.MaxTokens
	}
	if effort := req.Params.ReasoningEffort; effort != "" {
		body["reasoning"] = map[string]any{"effort": effort}
	}
	if t := req.Params.Temperature; t != nil && !req.Params.OmitTemperature {
		body["temperature"] = *t
	}
	if len(req.Include) > 0 {
		body["include"] = req.Include
	}
	if len(req.Tools) > 0 {
		body["tools"] = responsesTools(req.Tools)
	}
	if req.Stream {
		body["stream"] = true
	}
	return body
}

type chatMessage struct {
	Content          common.RawMessage   `json:"content"`
	Reasoning        common.RawMessage   `json:"reasoning"`
	ReasoningContent common.RawMessage   `json:"reasoning_content"`
	ToolCalls        common.RawMessage   `json:"tool_calls"`
	ReasoningDetails []common.RawMessage `json:"reasoning_details"`
}

type chatChoice struct {
	Message      *chatMessage      `json:"message"`
	Delta        *chatMessage      `json:"delta"`
	FinishReason common.RawMessage `json:"finish_reason"`
}

// routerCostDetails is OpenRouter's usage.cost_details: what the upstream
// provider charged, in total or split into input (prompt) and output
// (completions) parts.
type routerCostDetails struct {
	UpstreamInferenceCost            jsonNumber `json:"upstream_inference_cost"`
	UpstreamInferenceInputCost       jsonNumber `json:"upstream_inference_input_cost"`
	UpstreamInferenceOutputCost      jsonNumber `json:"upstream_inference_output_cost"`
	UpstreamInferencePromptCost      jsonNumber `json:"upstream_inference_prompt_cost"`
	UpstreamInferenceCompletionsCost jsonNumber `json:"upstream_inference_completions_cost"`
}

// byokUpstreamCost is the provider's charge for a request billed to the
// account's own provider key (usage.is_byok), which usage.cost (then only
// the router's fee, or 0) leaves out; nil for any other request, whose
// usage.cost already includes the upstream cost.
func byokUpstreamCost(byok bool, d *routerCostDetails) *float64 {
	if !byok || d == nil {
		return nil
	}
	if d.UpstreamInferenceCost.ok {
		return d.UpstreamInferenceCost.ptr()
	}
	input, output := d.UpstreamInferenceInputCost, d.UpstreamInferenceOutputCost
	if !input.ok {
		input = d.UpstreamInferencePromptCost
	}
	if !output.ok {
		output = d.UpstreamInferenceCompletionsCost
	}
	if !input.ok && !output.ok {
		return nil
	}
	total := input.v + output.v
	return &total
}

type chatUsage struct {
	PromptTokens        jsonCount `json:"prompt_tokens"`
	CompletionTokens    jsonCount `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens jsonCount `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens jsonCount `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	Cost        jsonNumber         `json:"cost"`
	IsBYOK      bool               `json:"is_byok"`
	CostDetails *routerCostDetails `json:"cost_details"`
}

type chatResponse struct {
	Choices  []chatChoice      `json:"choices"`
	Usage    *chatUsage        `json:"usage"`
	Provider common.RawMessage `json:"provider"`
	Error    common.RawMessage `json:"error"`
}

func (u *chatUsage) probeUsage() ProbeUsage {
	usage := ProbeUsage{Input: u.PromptTokens.ptr(), Output: u.CompletionTokens.ptr()}
	if u.PromptTokensDetails != nil {
		usage.Cached = u.PromptTokensDetails.CachedTokens.ptr()
	}
	if u.CompletionTokensDetails != nil {
		usage.Reasoning = u.CompletionTokensDetails.ReasoningTokens.ptr()
	}
	return usage
}

// applyCommon records the provider, usage, cost and error parts of a chat
// body or chunk.
func (r *chatResponse) applyCommon(f *responseFacts) {
	if provider := stringValue(r.Provider); provider != "" {
		f.provider = provider
	}
	if r.Usage != nil {
		f.usage = r.Usage.probeUsage()
		if cost := r.Usage.Cost.ptr(); cost != nil {
			f.cost = cost
		}
		if upstream := byokUpstreamCost(r.Usage.IsBYOK, r.Usage.CostDetails); upstream != nil {
			f.upstreamCost = upstream
		}
	}
	if common.GetJsonType(r.Error) == "object" {
		f.upstreamErr = upstreamErrorFromObject(r.Error)
	}
}

// addReasoningDetails records the signatures of OpenRouter reasoning_details
// (a signed reasoning text carries "signature", an encrypted item "data")
// and reports whether there were any details.
func addReasoningDetails(details []common.RawMessage, f *responseFacts) bool {
	for _, raw := range details {
		var detail struct {
			Signature common.RawMessage `json:"signature"`
			Data      common.RawMessage `json:"data"`
		}
		if common.Unmarshal(raw, &detail) != nil {
			continue
		}
		if sig := stringValue(detail.Signature); sig != "" {
			f.addSignature(sig)
		} else {
			f.addSignature(stringValue(detail.Data))
		}
	}
	return len(details) > 0
}

// contentText is the text of a chat content value: a string, or the text
// parts of a content array.
func contentText(raw common.RawMessage) string {
	switch common.GetJsonType(raw) {
	case "string":
		return stringValue(raw)
	case "array":
		var parts []struct {
			Type string            `json:"type"`
			Text common.RawMessage `json:"text"`
		}
		if common.Unmarshal(raw, &parts) != nil {
			return ""
		}
		var b strings.Builder
		for _, part := range parts {
			if part.Type == "" || part.Type == "text" || part.Type == "output_text" {
				b.WriteString(stringValue(part.Text))
			}
		}
		return b.String()
	}
	return ""
}

// hasItems reports whether raw is a non-empty JSON array.
func hasItems(raw common.RawMessage) bool {
	var items []common.RawMessage
	return common.GetJsonType(raw) == "array" && common.Unmarshal(raw, &items) == nil && len(items) > 0
}

func decodeChat(body []byte, f *responseFacts) error {
	var r chatResponse
	if err := common.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedResponse, err)
	}
	r.applyCommon(f)
	if len(r.Choices) == 0 {
		if f.upstreamErr != nil {
			return ErrIncompleteResponse
		}
		return fmt.Errorf("%w: no choices", ErrMalformedResponse)
	}
	choice := r.Choices[0]
	if m := choice.Message; m != nil {
		f.text.WriteString(contentText(m.Content))
		addReasoningDetails(m.ReasoningDetails, f)
		f.toolCall = hasItems(m.ToolCalls)
	}
	f.native = stringValue(choice.FinishReason)
	f.terminal = true
	if f.upstreamErr != nil {
		return ErrIncompleteResponse
	}
	return nil
}

// chatStream decodes chat completion chunks ending in "[DONE]".
type chatStream struct{}

func (chatStream) event(data []byte, f *responseFacts) bool {
	if bytes.Equal(data, []byte("[DONE]")) {
		f.terminal = true
		return false
	}
	var r chatResponse
	if common.Unmarshal(data, &r) != nil {
		return false
	}
	r.applyCommon(f)
	if len(r.Choices) == 0 {
		return false
	}
	choice := r.Choices[0]
	if native := stringValue(choice.FinishReason); native != "" {
		f.native = native
	}
	d := choice.Delta
	if d == nil {
		return false
	}
	text := contentText(d.Content)
	f.text.WriteString(text)
	content := text != ""
	if stringValue(d.Reasoning) != "" || stringValue(d.ReasoningContent) != "" {
		content = true
	}
	if addReasoningDetails(d.ReasoningDetails, f) {
		content = true
	}
	if hasItems(d.ToolCalls) {
		f.toolCall = true
		content = true
	}
	return content
}

func (chatStream) finish(*responseFacts) {}

type responsesUsage struct {
	InputTokens        jsonCount `json:"input_tokens"`
	OutputTokens       jsonCount `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens jsonCount `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails *struct {
		ReasoningTokens jsonCount `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	Cost        jsonNumber         `json:"cost"`
	IsBYOK      bool               `json:"is_byok"`
	CostDetails *routerCostDetails `json:"cost_details"`
}

type responsesResponse struct {
	Status            string `json:"status"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output   []common.RawMessage `json:"output"`
	Usage    *responsesUsage     `json:"usage"`
	Provider common.RawMessage   `json:"provider"`
	Error    common.RawMessage   `json:"error"`
}

type responsesItem struct {
	Type             string            `json:"type"`
	EncryptedContent common.RawMessage `json:"encrypted_content"`
	Content          common.RawMessage `json:"content"`
}

// apply records a whole Responses object. For the final object of a stream
// (streamed), text already streamed stays when the object has no message item.
func (r *responsesResponse) apply(f *responseFacts, streamed bool) {
	var text strings.Builder
	hasMessage := false
	var signatures []string
	toolCall := false
	for _, raw := range r.Output {
		var item responsesItem
		if common.Unmarshal(raw, &item) != nil {
			continue
		}
		switch item.Type {
		case "message":
			hasMessage = true
			text.WriteString(contentText(item.Content))
		case "reasoning":
			if sig := stringValue(item.EncryptedContent); sig != "" {
				signatures = append(signatures, sig)
			}
		case "function_call":
			toolCall = true
		}
	}
	if hasMessage || !streamed {
		f.text.Reset()
		f.text.WriteString(text.String())
	}
	f.signatures = signatures
	f.toolCall = toolCall
	f.native = r.Status
	if r.IncompleteDetails != nil && r.IncompleteDetails.Reason != "" {
		f.native = r.IncompleteDetails.Reason
	}
	if provider := stringValue(r.Provider); provider != "" {
		f.provider = provider
	}
	if u := r.Usage; u != nil {
		f.usage = ProbeUsage{Input: u.InputTokens.ptr(), Output: u.OutputTokens.ptr()}
		if u.InputTokensDetails != nil {
			f.usage.Cached = u.InputTokensDetails.CachedTokens.ptr()
		}
		if u.OutputTokensDetails != nil {
			f.usage.Reasoning = u.OutputTokensDetails.ReasoningTokens.ptr()
		}
		if cost := u.Cost.ptr(); cost != nil {
			f.cost = cost
		}
		if upstream := byokUpstreamCost(u.IsBYOK, u.CostDetails); upstream != nil {
			f.upstreamCost = upstream
		}
	}
	if common.GetJsonType(r.Error) == "object" {
		f.upstreamErr = upstreamErrorFromObject(r.Error)
	}
}

// complete reports whether the object is a finished result: "completed",
// or "incomplete" (an output limit, reported as FinishLength).
func (r *responsesResponse) complete() bool {
	return r.Status == "completed" || r.Status == "incomplete"
}

func decodeResponses(body []byte, f *responseFacts) error {
	var r responsesResponse
	if err := common.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedResponse, err)
	}
	if r.Status == "" && r.Output == nil {
		if common.GetJsonType(r.Error) == "object" {
			f.upstreamErr = upstreamErrorFromObject(r.Error)
			return ErrIncompleteResponse
		}
		return fmt.Errorf("%w: no output", ErrMalformedResponse)
	}
	r.apply(f, false)
	f.terminal = true
	if !r.complete() || f.upstreamErr != nil {
		return ErrIncompleteResponse
	}
	return nil
}

// responsesStream decodes Responses events. The final response object
// (response.completed, .incomplete or .failed) is authoritative, except that
// it never erases what the item and delta events already delivered: streamed
// text stays when it has no message item, the signatures of finished
// reasoning items stay when it carries none, and a finished function call
// stays a tool call. Without it the streamed deltas and finished items stand.
type responsesStream struct {
	final      bool
	signatures []string
	toolCall   bool
}

func (s *responsesStream) event(data []byte, f *responseFacts) bool {
	var ev struct {
		Type     string             `json:"type"`
		Delta    common.RawMessage  `json:"delta"`
		Item     *responsesItem     `json:"item"`
		Response *responsesResponse `json:"response"`
		Code     common.RawMessage  `json:"code"`
		Message  common.RawMessage  `json:"message"`
	}
	if common.Unmarshal(data, &ev) != nil {
		return false
	}
	switch ev.Type {
	case "response.output_text.delta":
		text := stringValue(ev.Delta)
		f.text.WriteString(text)
		return text != ""
	case "response.output_item.done":
		if ev.Item == nil {
			return false
		}
		switch ev.Item.Type {
		case "reasoning":
			if sig := stringValue(ev.Item.EncryptedContent); sig != "" {
				s.signatures = append(s.signatures, sig)
			}
		case "function_call":
			s.toolCall = true
		}
		return false
	case "response.completed", "response.incomplete", "response.failed":
		if ev.Response != nil {
			ev.Response.apply(f, true)
			s.final = true
			f.terminal = ev.Response.complete()
		}
		return false
	case "error":
		f.upstreamErr = &UpstreamError{
			Code:    boundText(scalarText(ev.Code), 128),
			Message: boundText(stringValue(ev.Message), maxErrorTextLen),
		}
		return false
	}
	// Reasoning text, reasoning summary, refusal and tool argument deltas.
	return strings.HasSuffix(ev.Type, ".delta")
}

func (s *responsesStream) finish(f *responseFacts) {
	if !s.final || len(f.signatures) == 0 {
		f.signatures = s.signatures
	}
	f.toolCall = f.toolCall || s.toolCall
}
