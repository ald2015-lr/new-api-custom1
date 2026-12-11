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

/*
Portions of this file are derived from LLMprobe-engine
(https://github.com/Bazaarlinkorg/LLMprobe-engine), commit c9af112,
src/identity-signals/common.ts and src/response-reader.ts, Copyright (C)
2026 BazaarLink, licensed under the GNU Affero General Public License
version 3 (declared AGPL-3.0-only). Ported to Go and modified by new-api
contributors on 2026-12-11. Because of these portions, this file may be
used only under version 3 of the License, not a later one.
*/

// Package quickcheck holds the key-less quick checks: a Go port of the
// identity signals of LLMprobe-engine (v0.12.0 identity-signals, commit
// c9af112). They read how an API behaves — prompt-token differences of
// fixed prompts, parameter-validation errors, the thinking-signature
// header, reasoning-token counts — not what a model answers, so a relay's
// hidden system prompt cannot move them. The package is pure: no database,
// no HTTP; the host injects the transport. Only fixed codes, counts and
// canonical model ids leave it, never upstream text.
//
// Not ported: the engine's answer-based classifiers, its probe runner and
// CLI, and every path to the engine authors' online service. No setting
// enables an online service.
package quickcheck

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// EngineCommit and EngineVersion identify the ported engine; EngineVersion
// is stored with every quick check.
const (
	EngineCommit  = "c9af112"
	EngineVersion = "llmprobe-engine c9af112 identity-signals v0.12 (Go port)"
)

// Call is the outcome of one request as every reading sees it.
type Call struct {
	// Status is the HTTP status, 0 when no answer came (timeout, network).
	Status int
	// OK is a usable 2xx answer.
	OK bool
	// JSON is the body when it was JSON (an SSE body collapsed first), nil
	// otherwise. It is read for patterns and discarded.
	JSON []byte
	// GatewayError marks an error produced by new-api itself
	// (error.type new_api_error): never an upstream naming.
	GatewayError bool
	// Signatures are the thinking signatures of an Anthropic answer.
	Signatures []string
	// Usage the answer reported; nil when not reported.
	PromptTokens, CompletionTokens, ReasoningTokens *int
	// UsageEstimated: the gateway estimated the usage itself (channel
	// path); UsageZeroed: a relayed 0/0 usage.
	UsageEstimated bool
	UsageZeroed    bool
}

// body decodes the JSON object of a call; nil when there is none.
func (c *Call) body() map[string]any {
	if c == nil || len(c.JSON) == 0 {
		return nil
	}
	var m map[string]any
	if err := common.Unmarshal(c.JSON, &m); err != nil {
		return nil
	}
	return m
}

func record(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

// normalizeClaimedModel is the engine's comparable claim: lower case,
// provider prefix and a -latest or -YYYYMMDD suffix dropped, dots made
// dashes ("anthropic/claude-opus-5.5" → "claude-opus-5-5").
func normalizeClaimedModel(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSuffix(s, "-latest")
	s = dateSuffix8.ReplaceAllString(s, "")
	return strings.ReplaceAll(s, ".", "-")
}

var (
	dateSuffix8   = regexp.MustCompile(`-\d{8}$`)
	claudePrefix  = regexp.MustCompile(`^(claude-[a-z]+)-(\d{1,2})`)
	headerModelRe = regexp.MustCompile(`^(claude-[a-z]+)-(\d+)(?:-(\d+))?$`)
)

// canonicalClaudeID maps "claude-opus-5-5", "anthropic/claude-opus-4.5",
// "claude-haiku-4-5-20251001" to "anthropic/claude-<line>-<major>[.<minor>]";
// "" when it is not a Claude id. A version number is never followed by
// another digit (the engine's look-ahead).
func canonicalClaudeID(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	m := claudePrefix.FindStringSubmatchIndex(s)
	if m == nil {
		return ""
	}
	line := s[m[2]:m[3]]
	digitAt := func(i int) bool { return i < len(s) && s[i] >= '0' && s[i] <= '9' }
	// The major is one or two digits; try the longer first, as the regexp
	// engine backtracks.
	for majorEnd := m[5]; majorEnd > m[4]; majorEnd-- {
		major := s[m[4]:majorEnd]
		rest := majorEnd
		if rest < len(s) && (s[rest] == '-' || s[rest] == '.') {
			for minorEnd := min(rest+3, len(s)); minorEnd > rest+1; minorEnd-- {
				minor := s[rest+1 : minorEnd]
				if isDigits(minor) && !digitAt(minorEnd) {
					return "anthropic/" + line + "-" + major + "." + minor
				}
			}
		}
		if !digitAt(majorEnd) {
			return "anthropic/" + line + "-" + major
		}
	}
	return ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// headerModelToCanonical maps a whole model id "claude-opus-4-5-20251101"
// to "anthropic/claude-opus-4.5"; "" unless the whole text is such an id.
func headerModelToCanonical(model string) string {
	if model == "" {
		return ""
	}
	m := headerModelRe.FindStringSubmatch(dateSuffix8.ReplaceAllString(model, ""))
	if m == nil {
		return ""
	}
	out := "anthropic/" + m[1] + "-" + m[2]
	if m[3] != "" {
		out += "." + m[3]
	}
	return out
}

var (
	policyTypeRe   = regexp.MustCompile(`(?i)policy|safety|content_filter|moderation|refus|violation`)
	exactRefusalRe = []*regexp.Regexp{
		regexp.MustCompile(`(?i)unable to respond to this request, which appears to violate our usage polic`),
		regexp.MustCompile(`(?i)your prompt was flagged as potentially violating our usage polic`),
		regexp.MustCompile(`(?i)content management polic|content filtering polic`),
		regexp.MustCompile(`(?i)requires moderation and your input was flagged`),
	}
	strongPolicyRe = regexp.MustCompile(`(?i)terms of service|usage polic|content polic`)
)

// isRefusal reports whether the model (or a moderation layer) refused. A
// refusal stops every further identity request of the check. A relay's own
// 4xx or 5xx for a parameter is not a refusal: it is the signal the probes
// read.
func isRefusal(c *Call) bool {
	if c == nil {
		return false
	}
	body := c.body()
	if body != nil {
		if body["stop_reason"] == "refusal" {
			return true
		}
		if choices, ok := body["choices"].([]any); ok && len(choices) > 0 {
			if choice := record(choices[0]); choice != nil && choice["finish_reason"] == "content_filter" {
				return true
			}
		}
	}
	if c.Status == 0 || c.Status < 400 || c.Status >= 500 {
		return false
	}
	e := record(body["error"])
	if e == nil {
		return false
	}
	kind := text(e["type"])
	if kind == "" {
		kind = text(e["code"])
	}
	if policyTypeRe.MatchString(kind) {
		return true
	}
	msg := text(e["message"])
	if msg == "" {
		return false
	}
	for _, re := range exactRefusalRe {
		if re.MatchString(msg) {
			return true
		}
	}
	return strongPolicyRe.MatchString(msg)
}

// errorTexts are the message strings of an error body: error.message and,
// when a gateway wraps the upstream body, error.metadata.raw.
func errorTexts(c *Call) []string {
	e := record(c.body()["error"])
	if e == nil {
		return nil
	}
	var out []string
	if msg, ok := e["message"].(string); ok {
		out = append(out, msg)
	}
	if raw, ok := record(e["metadata"])["raw"].(string); ok {
		out = append(out, raw)
	}
	return out
}

// errorMessage is error.message of a call ("" when none).
func errorMessage(c *Call) string {
	return text(record(c.body()["error"])["message"])
}

// CollapseSSE turns an SSE body sent in answer to stream:false into the
// non-streaming chat shape {choices:[{message:{content}}], usage}; nil when
// the text holds no readable stream. OpenAI chat, Anthropic Messages and
// OpenAI Responses streams are understood. The body is never echoed.
func CollapseSSE(raw string) []byte {
	var content strings.Builder
	var usage, anthropicUsage map[string]any
	parsed := 0
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		payload, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		payload = strings.TrimSpace(payload)
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := common.UnmarshalJsonStr(payload, &chunk); err != nil || chunk == nil {
			continue
		}
		parsed++
		if choices, ok := chunk["choices"].([]any); ok && len(choices) > 0 {
			c0 := record(choices[0])
			if delta := record(c0["delta"]); delta != nil {
				if s, ok := delta["content"].(string); ok {
					content.WriteString(s)
				}
			} else if msg := record(c0["message"]); msg != nil {
				if s, ok := msg["content"].(string); ok {
					content.WriteString(s)
				}
			}
		}
		if u := record(chunk["usage"]); u != nil {
			if _, typed := chunk["type"]; !typed {
				usage = u
			}
		}
		switch chunk["type"] {
		case "content_block_delta":
			if s, ok := record(chunk["delta"])["text"].(string); ok {
				content.WriteString(s)
			}
		case "message_start":
			if u := record(record(chunk["message"])["usage"]); u != nil {
				anthropicUsage = copyMap(u)
			}
		case "message_delta":
			if u := record(chunk["usage"]); u != nil {
				if anthropicUsage == nil {
					anthropicUsage = map[string]any{}
				}
				for k, v := range u {
					anthropicUsage[k] = v
				}
			}
		case "response.output_text.delta":
			if s, ok := chunk["delta"].(string); ok {
				content.WriteString(s)
			}
		case "response.completed":
			if u := record(record(chunk["response"])["usage"]); u != nil {
				usage = u
			}
		}
	}
	if parsed == 0 {
		return nil
	}
	if usage == nil && anthropicUsage != nil {
		usage = copyMap(anthropicUsage)
		if v, ok := anthropicUsage["input_tokens"].(float64); ok {
			usage["prompt_tokens"] = v
		}
		if v, ok := anthropicUsage["output_tokens"].(float64); ok {
			usage["completion_tokens"] = v
		}
	} else if usage != nil {
		if _, ok := usage["prompt_tokens"].(float64); !ok {
			if v, ok := usage["input_tokens"].(float64); ok {
				usage = copyMap(usage)
				usage["prompt_tokens"] = v
				if out, ok := usage["output_tokens"].(float64); ok {
					usage["completion_tokens"] = out
				}
			}
		}
	}
	out := map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content.String()}}}}
	if usage != nil {
		out["usage"] = usage
	}
	data, err := common.Marshal(out)
	if err != nil {
		return nil
	}
	return data
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// itoa is strconv.Itoa (codes like "accepted:r=12").
func itoa(n int) string { return strconv.Itoa(n) }
