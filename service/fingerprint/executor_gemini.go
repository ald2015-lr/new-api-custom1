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

// geminiRequestBody builds a generateContent request. System messages become
// "systemInstruction"; assistant turns use the "model" role.
func geminiRequestBody(req ProbeRequest, history []common.RawMessage) map[string]any {
	var system []string
	contents := make([]any, 0, len(req.Messages)+len(history))
	for _, m := range req.Messages {
		role := "user"
		switch m.Role {
		case RoleSystem:
			system = append(system, m.Content)
			continue
		case RoleAssistant:
			role = "model"
		}
		contents = append(contents, map[string]any{"role": role, "parts": []any{map[string]any{"text": m.Content}}})
	}
	for _, item := range history {
		contents = append(contents, item)
	}
	body := map[string]any{"contents": contents}
	if len(system) > 0 {
		body["systemInstruction"] = map[string]any{"parts": []any{map[string]any{"text": strings.Join(system, "\n\n")}}}
	}
	generation := map[string]any{}
	if req.MaxTokens != 0 {
		generation["maxOutputTokens"] = req.MaxTokens
	}
	if t := req.Params.Temperature; t != nil && !req.Params.OmitTemperature {
		generation["temperature"] = *t
	}
	if effort := req.Params.ReasoningEffort; effort != "" {
		generation["thinkingConfig"] = map[string]any{"thinkingLevel": effort}
	}
	if len(generation) > 0 {
		body["generationConfig"] = generation
	}
	if len(req.Tools) > 0 {
		declarations := make([]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			fn := map[string]any{"name": tool.Name}
			if tool.Description != "" {
				fn["description"] = tool.Description
			}
			if tool.Parameters != nil {
				fn["parameters"] = tool.Parameters
			}
			declarations = append(declarations, fn)
		}
		body["tools"] = []any{map[string]any{"functionDeclarations": declarations}}
	}
	return body
}

type geminiUsage struct {
	PromptTokenCount        jsonCount `json:"promptTokenCount"`
	CandidatesTokenCount    jsonCount `json:"candidatesTokenCount"`
	ThoughtsTokenCount      jsonCount `json:"thoughtsTokenCount"`
	CachedContentTokenCount jsonCount `json:"cachedContentTokenCount"`
}

// probeUsage reads usageMetadata. The API leaves zero counts out (proto3
// JSON), so a count missing from a present usageMetadata is zero. Thinking
// tokens are output tokens.
func (u *geminiUsage) probeUsage() ProbeUsage {
	input := u.PromptTokenCount.n
	output := u.CandidatesTokenCount.n + u.ThoughtsTokenCount.n
	cached := u.CachedContentTokenCount.n
	reasoning := u.ThoughtsTokenCount.n
	return ProbeUsage{Input: &input, Output: &output, Cached: &cached, Reasoning: &reasoning}
}

type geminiResponse struct {
	Candidates []struct {
		Content struct {
			Parts []common.RawMessage `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata  *geminiUsage `json:"usageMetadata"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Error common.RawMessage `json:"error"`
}

// apply records one response or stream chunk and reports whether it carried
// generated content. A finish reason or a blocked prompt ends the answer.
func (r *geminiResponse) apply(f *responseFacts) bool {
	if r.UsageMetadata != nil {
		f.usage = r.UsageMetadata.probeUsage()
	}
	if common.GetJsonType(r.Error) == "object" {
		f.upstreamErr = upstreamErrorFromObject(r.Error)
	}
	if len(r.Candidates) == 0 {
		if r.PromptFeedback != nil && r.PromptFeedback.BlockReason != "" {
			f.native = r.PromptFeedback.BlockReason
			f.terminal = true
		}
		return false
	}
	candidate := r.Candidates[0]
	content := false
	for _, raw := range candidate.Content.Parts {
		var part struct {
			Text             common.RawMessage `json:"text"`
			Thought          bool              `json:"thought"`
			ThoughtSignature common.RawMessage `json:"thoughtSignature"`
			FunctionCall     common.RawMessage `json:"functionCall"`
		}
		if common.Unmarshal(raw, &part) != nil {
			continue
		}
		content = true
		if !part.Thought {
			f.text.WriteString(stringValue(part.Text))
		}
		f.addSignature(stringValue(part.ThoughtSignature))
		if common.GetJsonType(part.FunctionCall) == "object" {
			f.toolCall = true
		}
	}
	if candidate.FinishReason != "" {
		f.native = candidate.FinishReason
		f.terminal = true
	}
	return content
}

func decodeGemini(body []byte, f *responseFacts) error {
	var r geminiResponse
	if err := common.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedResponse, err)
	}
	r.apply(f)
	if f.upstreamErr != nil {
		return ErrIncompleteResponse
	}
	if r.Candidates == nil && !f.terminal {
		return fmt.Errorf("%w: no candidates", ErrMalformedResponse)
	}
	f.terminal = true
	return nil
}

// geminiStream decodes streamGenerateContent chunks (?alt=sse). Each chunk
// is a partial response; the one with a finish reason ends the stream.
type geminiStream struct{}

func (geminiStream) event(data []byte, f *responseFacts) bool {
	var r geminiResponse
	if common.Unmarshal(data, &r) != nil {
		return false
	}
	return r.apply(f)
}

func (geminiStream) finish(*responseFacts) {}
