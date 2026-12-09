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
	"fmt"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// anthropicRequestBody builds a messages request. System messages become
// the top-level "system" text (the caller adds an OpenRouter provider pin).
func anthropicRequestBody(req ProbeRequest, history []common.RawMessage) map[string]any {
	var system []string
	messages := make([]any, 0, len(req.Messages)+len(history))
	for _, m := range req.Messages {
		if m.Role == RoleSystem {
			system = append(system, m.Content)
			continue
		}
		messages = append(messages, map[string]any{"role": m.Role, "content": m.Content})
	}
	for _, item := range history {
		messages = append(messages, item)
	}
	body := map[string]any{"model": req.Model, "messages": messages}
	if len(system) > 0 {
		body["system"] = strings.Join(system, "\n\n")
	}
	if req.MaxTokens != 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if req.Params.Thinking != "" {
		body["thinking"] = map[string]any{"type": req.Params.Thinking}
	}
	if effort := req.Params.ReasoningEffort; effort != "" {
		body["output_config"] = map[string]any{"effort": effort}
	}
	if t := req.Params.Temperature; t != nil && !req.Params.OmitTemperature {
		body["temperature"] = *t
	}
	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			schema := tool.Parameters
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			fn := map[string]any{"name": tool.Name, "input_schema": schema}
			if tool.Description != "" {
				fn["description"] = tool.Description
			}
			tools = append(tools, fn)
		}
		body["tools"] = tools
	}
	if req.Stream {
		body["stream"] = true
	}
	return body
}

type anthropicUsage struct {
	InputTokens              jsonCount `json:"input_tokens"`
	OutputTokens             jsonCount `json:"output_tokens"`
	CacheCreationInputTokens jsonCount `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     jsonCount `json:"cache_read_input_tokens"`
	OutputTokensDetails      *struct {
		ThinkingTokens jsonCount `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
	Cost        jsonNumber         `json:"cost"`
	IsBYOK      bool               `json:"is_byok"`
	CostDetails *routerCostDetails `json:"cost_details"`
}

// probeUsage counts cache reads and writes as input, as the API bills and
// as a gateway that flattens the cache fields reports them.
func (u *anthropicUsage) probeUsage() ProbeUsage {
	usage := ProbeUsage{Output: u.OutputTokens.ptr(), Cached: u.CacheReadInputTokens.ptr()}
	if u.InputTokens.ok {
		input := u.InputTokens.n + u.CacheReadInputTokens.n + u.CacheCreationInputTokens.n
		usage.Input = &input
	}
	if u.OutputTokensDetails != nil {
		usage.Reasoning = u.OutputTokensDetails.ThinkingTokens.ptr()
	}
	return usage
}

// overlay takes the counts next reports; stream counts are cumulative.
func (u *anthropicUsage) overlay(next *anthropicUsage) {
	for _, pair := range []struct{ dst, src *jsonCount }{
		{&u.InputTokens, &next.InputTokens},
		{&u.OutputTokens, &next.OutputTokens},
		{&u.CacheCreationInputTokens, &next.CacheCreationInputTokens},
		{&u.CacheReadInputTokens, &next.CacheReadInputTokens},
	} {
		if pair.src.ok {
			*pair.dst = *pair.src
		}
	}
	if next.OutputTokensDetails != nil {
		u.OutputTokensDetails = next.OutputTokensDetails
	}
	if next.Cost.ok {
		u.Cost = next.Cost
	}
	if next.CostDetails != nil {
		u.CostDetails = next.CostDetails
	}
	u.IsBYOK = u.IsBYOK || next.IsBYOK
}

type anthropicBlock struct {
	Type      string            `json:"type"`
	Text      common.RawMessage `json:"text"`
	Signature common.RawMessage `json:"signature"`
}

type anthropicResponse struct {
	Type       string              `json:"type"`
	Content    []common.RawMessage `json:"content"`
	StopReason common.RawMessage   `json:"stop_reason"`
	Usage      *anthropicUsage     `json:"usage"`
	Provider   common.RawMessage   `json:"provider"`
	Error      common.RawMessage   `json:"error"`
}

func decodeAnthropic(body []byte, f *responseFacts) error {
	var r anthropicResponse
	if err := common.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedResponse, err)
	}
	if common.GetJsonType(r.Error) == "object" {
		f.upstreamErr = upstreamErrorFromObject(r.Error)
		return ErrIncompleteResponse
	}
	if r.Type != "message" && r.Content == nil {
		return fmt.Errorf("%w: no message", ErrMalformedResponse)
	}
	for _, raw := range r.Content {
		var block anthropicBlock
		if common.Unmarshal(raw, &block) != nil {
			continue
		}
		switch block.Type {
		case "text":
			f.text.WriteString(stringValue(block.Text))
		case "thinking":
			f.addSignature(stringValue(block.Signature))
		case "tool_use":
			f.toolCall = true
		}
	}
	f.native = stringValue(r.StopReason)
	if r.Usage != nil {
		f.usage = r.Usage.probeUsage()
		f.cost = r.Usage.Cost.ptr()
		f.upstreamCost = byokUpstreamCost(r.Usage.IsBYOK, r.Usage.CostDetails)
	}
	f.provider = stringValue(r.Provider)
	f.terminal = true
	return nil
}

// anthropicStream decodes message events: message_start carries the first
// usage, content blocks stream text, thinking and signature deltas,
// message_delta the stop reason and cumulative usage, message_stop ends.
type anthropicStream struct {
	usage    anthropicUsage
	hasUsage bool
	// signatures of the thinking blocks still open, by block index
	signatures map[int]*strings.Builder
}

func (s *anthropicStream) event(data []byte, f *responseFacts) bool {
	var ev struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message *struct {
			Usage    *anthropicUsage   `json:"usage"`
			Provider common.RawMessage `json:"provider"`
		} `json:"message"`
		ContentBlock *anthropicBlock   `json:"content_block"`
		Delta        common.RawMessage `json:"delta"`
		Usage        *anthropicUsage   `json:"usage"`
		Provider     common.RawMessage `json:"provider"`
		Error        common.RawMessage `json:"error"`
	}
	if common.Unmarshal(data, &ev) != nil {
		return false
	}
	if provider := stringValue(ev.Provider); provider != "" {
		f.provider = provider
	}
	switch ev.Type {
	case "message_start":
		if ev.Message != nil {
			if ev.Message.Usage != nil {
				s.usage.overlay(ev.Message.Usage)
				s.hasUsage = true
			}
			if provider := stringValue(ev.Message.Provider); provider != "" {
				f.provider = provider
			}
		}
	case "content_block_start":
		if ev.ContentBlock == nil {
			return false
		}
		switch ev.ContentBlock.Type {
		case "text":
			text := stringValue(ev.ContentBlock.Text)
			f.text.WriteString(text)
			return text != ""
		case "thinking":
			if s.signatures == nil {
				s.signatures = map[int]*strings.Builder{}
			}
			sig := &strings.Builder{}
			sig.WriteString(stringValue(ev.ContentBlock.Signature))
			s.signatures[ev.Index] = sig
		case "tool_use":
			f.toolCall = true
			return true
		}
	case "content_block_delta":
		var delta struct {
			Type      string            `json:"type"`
			Text      common.RawMessage `json:"text"`
			Signature common.RawMessage `json:"signature"`
		}
		if common.Unmarshal(ev.Delta, &delta) != nil {
			return false
		}
		switch delta.Type {
		case "text_delta":
			text := stringValue(delta.Text)
			f.text.WriteString(text)
			return text != ""
		case "signature_delta":
			if sig, ok := s.signatures[ev.Index]; ok {
				sig.WriteString(stringValue(delta.Signature))
			}
		}
		// Thinking text, signatures and tool input are generated content too.
		return true
	case "content_block_stop":
		// A finished thinking block: its signature is complete.
		if sig, ok := s.signatures[ev.Index]; ok {
			f.addSignature(sig.String())
			delete(s.signatures, ev.Index)
		}
	case "message_delta":
		var delta struct {
			StopReason common.RawMessage `json:"stop_reason"`
		}
		if common.Unmarshal(ev.Delta, &delta) == nil {
			if reason := stringValue(delta.StopReason); reason != "" {
				f.native = reason
			}
		}
		if ev.Usage != nil {
			s.usage.overlay(ev.Usage)
			s.hasUsage = true
		}
	case "message_stop":
		f.terminal = true
	case "error":
		if common.GetJsonType(ev.Error) == "object" {
			f.upstreamErr = upstreamErrorFromObject(ev.Error)
		} else {
			f.upstreamErr = &UpstreamError{}
		}
	}
	return false
}

// finish reports the message's cumulative usage and costs. It deliberately
// does not flush s.signatures: a thinking block still open at the end of
// the stream was cut off and has an incomplete signature, so only blocks
// closed by content_block_stop contribute one.
func (s *anthropicStream) finish(f *responseFacts) {
	if s.hasUsage {
		f.usage = s.usage.probeUsage()
		f.cost = s.usage.Cost.ptr()
		f.upstreamCost = byokUpstreamCost(s.usage.IsBYOK, s.usage.CostDetails)
	}
}
