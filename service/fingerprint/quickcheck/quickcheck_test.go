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
src/__tests__/identity-signals-claude.test.ts, identity-signals-gemini.test.ts,
identity-signals-openai.test.ts, identity-signals-run.test.ts,
response-reader.test.ts and probe-payload-policy-scan.test.ts, Copyright (C)
2026 BazaarLink, licensed under the GNU Affero General Public License
version 3 (declared AGPL-3.0-only). Ported to Go and modified by new-api
contributors on 2026-12-11. Because of these portions, this file may be
used only under version 3 of the License, not a later one.
*/
package quickcheck

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shifted returns vector + offset on every probe.
func shifted(vector map[ProbeID]int, offset int) map[ProbeID]int {
	out := make(map[ProbeID]int, len(vector))
	for k, v := range vector {
		out[k] = v + offset
	}
	return out
}

func diffOf(d map[ProbeID]int) TokenizerDiff {
	return TokenizerDiff{RefTokens: 50, D: d}
}

// promptsFor builds the prompt-token counts that reproduce vector on top of
// a reference of ref tokens.
func promptsFor(vector map[ProbeID]int, ref int) map[ProbeID]int {
	out := map[ProbeID]int{ProbeSymbolExact: ref}
	for k, v := range vector {
		out[k] = ref + v
	}
	return out
}

func jsonCall(status int, body any) *Call {
	data, err := common.Marshal(body)
	if err != nil {
		panic(err)
	}
	return &Call{Status: status, OK: status >= 200 && status < 300, JSON: data}
}

func err400(message string) *Call {
	return jsonCall(400, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": message}})
}

var ok200 = jsonCall(200, map[string]any{"content": []any{map[string]any{"type": "text", "text": "OK"}}, "stop_reason": "end_turn"})

func intPtr(v int) *int { return &v }

var openaiVector = otherFamilyVectors["openai"]

func TestTokenizerClassesMatchTheEngine(t *testing.T) {
	t.Run("differences cancel a constant relay padding", func(t *testing.T) {
		td := AnalyzeTokenizerDiff(promptsFor(claudeTokenizerVectors["new"], 2400))
		assert.True(t, td.Inflated)
		assert.Equal(t, "new", ClassifyClaudeTokenizer(td).Tokenizer)
	})
	t.Run("old and new Claude tokenizers read exactly", func(t *testing.T) {
		assert.Equal(t, "old", ClassifyClaudeTokenizer(AnalyzeTokenizerDiff(promptsFor(claudeTokenizerVectors["old"], 100))).Tokenizer)
		c := ClassifyClaudeTokenizer(AnalyzeTokenizerDiff(promptsFor(claudeTokenizerVectors["new"], 100)))
		assert.Equal(t, ClaudeTokenizerClass{Tokenizer: "new", Evaluated: 16, NewHits: 16}, c)
	})
	t.Run("Claude abstentions", func(t *testing.T) {
		zero, other, few := map[ProbeID]int{}, map[ProbeID]int{}, map[ProbeID]int{}
		i := 0
		for k := range claudeTokenizerVectors["new"] {
			zero[k], other[k] = 0, 100+i
			if i < 5 {
				few[k] = claudeTokenizerVectors["new"][k]
			}
			i++
		}
		for _, c := range []struct {
			d    map[ProbeID]int
			want string
		}{{zero, "all_zero"}, {few, "too_few"}, {other, "not_claude"}} {
			assert.Equal(t, c.want, ClassifyClaudeTokenizer(diffOf(c.d)).Reason)
		}
		assert.Equal(t, 0, AnalyzeTokenizerDiff(map[ProbeID]int{"tok_count_num": 9}).RefTokens, "no reference, no difference")
	})
	t.Run("Gemini 4 and 3.x read exactly, also under an offset", func(t *testing.T) {
		assert.Equal(t, "g4", ClassifyGeminiTokenizer(diffOf(geminiBaseVectors["g4"])).Class)
		g3 := ClassifyGeminiTokenizer(diffOf(shifted(geminiBaseVectors["g3"], 7)))
		assert.Equal(t, [2]any{"g3", 13}, [2]any{g3.Class, g3.Hits})
	})
	t.Run("Gemini 4 language probes", func(t *testing.T) {
		merge := func(a, b map[ProbeID]int) map[ProbeID]int { return withOverrides(a, b) }
		assert.Equal(t, "argon", ClassifyGeminiTokenizer(diffOf(merge(geminiBaseVectors["g4"], geminiLingNoJump))).Sub)
		assert.Equal(t, "carbon_neon_hydrogen", ClassifyGeminiTokenizer(diffOf(shifted(merge(geminiBaseVectors["g4"], geminiLingJump), 3))).Sub)
		argonCarbon := merge(merge(geminiBaseVectors["g4"], geminiLingJump), map[ProbeID]int{"ling_de_chan": -30})
		assert.Equal(t, "argon_carbon", ClassifyGeminiTokenizer(diffOf(argonCarbon)).Sub)
	})
	t.Run("another family and the openai/deepseek near-tie", func(t *testing.T) {
		assert.Equal(t, "openai", ClassifyGeminiTokenizer(diffOf(openaiVector)).Class)
	})
	t.Run("Gemini abstentions", func(t *testing.T) {
		assert.Equal(t, "too_few", ClassifyGeminiTokenizer(diffOf(map[ProbeID]int{"cap_letter_count": -25})).Reason)
		noise := map[ProbeID]int{}
		for i, p := range geminiBase {
			noise[p] = i * 7
		}
		assert.Equal(t, "no_match", ClassifyGeminiTokenizer(diffOf(noise)).Reason)
	})
}

func TestGeminiClaimAndJudgement(t *testing.T) {
	assert.Equal(t, &GeminiClaim{Gen: "g4", Sub: "neon"}, geminiClaimOf("google/gemini-4-neon"))
	assert.Equal(t, &GeminiClaim{Gen: "g3"}, geminiClaimOf("[tag]gemini-3.8-flash-xyz"))
	assert.Nil(t, geminiClaimOf("gpt-5.4"))
	assert.Nil(t, geminiClaimOf("gemini-2.5-pro"), "Gemini 2.5 was never measured")

	g4 := ClassifyGeminiTokenizer(diffOf(geminiBaseVectors["g4"]))
	assert.Equal(t, "other_generation", judgeGemini(geminiClaimOf("gemini-3.8-flash"), g4, nil).Outcome)
	assert.Equal(t, "consistent", judgeGemini(geminiClaimOf("gemini-4-carbon"), g4, nil).Outcome)
	argon := ClassifyGeminiTokenizer(diffOf(withOverrides(geminiBaseVectors["g4"], geminiLingNoJump)))
	assert.Equal(t, GeminiJudgement{Outcome: "other_submodel", ObservedFamily: "google", ObservedModel: "Gemini 4 Argon", Source: "tokenizer"},
		*judgeGemini(geminiClaimOf("gemini-4-neon"), argon, nil))
	assert.Equal(t, "consistent", judgeGemini(geminiClaimOf("gemini-4-argon"), argon, nil).Outcome)
	assert.Equal(t, GeminiJudgement{Outcome: "other_family", ObservedFamily: "openai", Source: "tokenizer"},
		*judgeGemini(geminiClaimOf("gemini-4-argon"), ClassifyGeminiTokenizer(diffOf(openaiVector)), nil))
	assert.Nil(t, judgeGemini(geminiClaimOf("claude-opus-5"), g4, nil))

	okCall := func(prompt int) *Call {
		c := jsonCall(200, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "OK"}}}})
		c.PromptTokens = intPtr(prompt)
		return c
	}
	bad := jsonCall(400, map[string]any{"error": map[string]any{"message": "max_tokens is too large"}})
	assert.Equal(t, []string{"short_tokens"}, decideGeminiActive(okCall(7), okCall(7)).NotG4)
	assert.Equal(t, []string{"output_cap"}, decideGeminiActive(okCall(41), bad).NotG4)
	padded := decideGeminiActive(okCall(900), okCall(900))
	assert.Equal(t, [3]any{0, "accepted", 900}, [3]any{len(padded.NotG4), padded.Cap, *padded.ShortTokens})

	none := ClassifyGeminiTokenizer(TokenizerDiff{})
	active := decideGeminiActive(okCall(7), bad)
	assert.Equal(t, GeminiJudgement{Outcome: "other_generation", Source: "active"}, *judgeGemini(geminiClaimOf("gemini-4-neon"), none, &active))
	assert.Equal(t, "no_info", judgeGemini(geminiClaimOf("gemini-3.8-flash"), none, &active).Outcome)
	assert.Equal(t, "consistent", judgeGemini(geminiClaimOf("gemini-4-neon"), g4, &active).Outcome)
}

// fakeSend answers probes from a table (ok200-like default) and records
// the order.
type fakeSend struct {
	answers map[ProbeID]*Call
	def     *Call
	sent    []ProbeID
}

func (f *fakeSend) send(_ context.Context, p Probe) (*Call, bool) {
	f.sent = append(f.sent, p.ID)
	if c, ok := f.answers[p.ID]; ok {
		return c, false
	}
	return f.def, false
}

func TestGeminiActiveCollection(t *testing.T) {
	claim := NewClaim("gemini-4-neon")
	f := &fakeSend{def: func() *Call { c := jsonCall(200, map[string]any{}); c.PromptTokens = intPtr(38); return c }()}
	a := CollectActive(context.Background(), claim, SetLite, PathSite, f.send)
	assert.Equal(t, []ProbeID{ProbeGeminiShort, ProbeGeminiCap}, f.sent, "the short request first")
	assert.Equal(t, "ok", a.Gemini.Status)

	dead := &fakeSend{def: &Call{}}
	assert.Equal(t, "endpoint_error", CollectActive(context.Background(), claim, SetLite, PathSite, dead.send).Gemini.Status)
	assert.Len(t, dead.sent, 1, "a dead endpoint stops before the second request")
	refused := &fakeSend{def: jsonCall(200, map[string]any{"choices": []any{map[string]any{"finish_reason": "content_filter"}}})}
	assert.Equal(t, "refused", CollectActive(context.Background(), claim, SetLite, PathSite, refused.send).Gemini.Status)
	assert.Empty(t, (&fakeSend{}).sent)
	assert.Empty(t, activePlan(NewClaim("gemini-3.8-flash"), SetStandard, PathSite), "the Gemini active signals only speak against Gemini 4 claims")
}

// signature builds a synthetic thinking signature with a minimal protobuf
// writer.
func signature(model string, envelope int) string {
	varint := func(n int) []byte {
		var out []byte
		for {
			b := byte(n & 0x7f)
			n >>= 7
			if n != 0 {
				b |= 0x80
			}
			out = append(out, b)
			if n == 0 {
				return out
			}
		}
	}
	field := func(f int, data []byte) []byte {
		return append(append(varint(f*8+2), varint(len(data))...), data...)
	}
	header := field(8, []byte("thinking"))
	if model != "" {
		header = append(header, field(6, []byte(model))...)
	}
	header = append(header, field(3, []byte("account-and-uuid-not-returned"))...)
	body := append(field(1, header), field(2, []byte("sealed-ciphertext"))...)
	var top []byte
	if envelope >= 0 {
		top = append(varint(8), varint(envelope)...)
	}
	return base64.StdEncoding.EncodeToString(append(top, field(2, body)...))
}

func TestClaudeSignalsMatchTheEngine(t *testing.T) {
	t.Run("signature header", func(t *testing.T) {
		h := decodeSignatureHeader(signature("claude-opus-4-5-20251101", -1))
		require.NotNil(t, h)
		assert.Equal(t, [3]any{(*int)(nil), "claude-opus-4-5-20251101", false}, [3]any{h.Envelope, h.Model, h.Compact})
		h = decodeSignatureHeader(signature("claude-fable-5", 4))
		require.NotNil(t, h)
		assert.Equal(t, [3]any{4, "claude-fable-5", false}, [3]any{*h.Envelope, h.Model, h.Compact})
		compact := decodeSignatureHeader(signature("", 2))
		require.NotNil(t, compact)
		assert.True(t, compact.Compact)
		assert.Nil(t, decodeSignatureHeader("not a signature"))
		assert.Nil(t, decodeSignatureHeader(base64.StdEncoding.EncodeToString([]byte("hello world, this is text"))))
		assert.Empty(t, decodeSignatureHeader(signature("../etc/passwd", 2)).Model)
		s := summarizeSignatures([]string{signature("claude-opus-4-5-20251101", 2), signature("", 2), "garbage!!"})
		assert.Equal(t, SignatureSummary{N: 3, Unreadable: 1, Compact: 1, Models: []string{"anthropic/claude-opus-4.5"}}, *s)
		assert.Nil(t, summarizeSignatures(nil))
	})

	t.Run("behaviour answers", func(t *testing.T) {
		cases := []struct {
			call *Call
			want behaviorCode
		}{
			{err400("claude-opus-5-5 does not support forced tool_choice"), behaviorCode{"named", "anthropic/claude-opus-5.5"}},
			{err400("'claude-haiku-4-5-20251001' does not support x"), behaviorCode{"named", "anthropic/claude-haiku-4.5"}},
			{err400("tool_choice is not supported on anthropic/claude-opus-5.5-20260921."), behaviorCode{"named", "anthropic/claude-opus-5.5"}},
			{err400("thinking.type: is not supported for this model"), behaviorCode{kind: "generic"}},
			{err400(`tool_choice type "tool" and "any" are not supported for this model`), behaviorCode{kind: "generic_v1"}},
			{err400("Upstream request failed (request id: 1)"), behaviorCode{kind: "masked"}},
			{ok200, behaviorCode{kind: "accepted"}},
			{&Call{Status: 404}, behaviorCode{kind: "unavailable"}},
			{jsonCall(200, map[string]any{"stop_reason": "refusal"}), behaviorCode{kind: "refused"}},
			{nil, behaviorCode{kind: "error"}},
			{err400(`Model "claude-sonnet-4-5" is not supported by any configured account`), behaviorCode{kind: "rejected_other"}},
			{func() *Call { c := err400("claude-opus-5-5 does not support x"); c.GatewayError = true; return c }(), behaviorCode{kind: "error"}},
		}
		for i, c := range cases {
			assert.Equal(t, c.want, classifyBehavior(c.call), "case %d", i)
		}
	})

	t.Run("behaviour decisions", func(t *testing.T) {
		obs := func(pairs ...any) map[ProbeID]behaviorCode {
			m := map[ProbeID]behaviorCode{}
			for i := 0; i < len(pairs); i += 2 {
				m[pairs[i].(ProbeID)] = pairs[i+1].(behaviorCode)
			}
			return m
		}
		g, gv1, acc, masked := behaviorCode{kind: "generic"}, behaviorCode{kind: "generic_v1"}, behaviorCode{kind: "accepted"}, behaviorCode{kind: "masked"}
		assert.Equal(t, "anthropic/claude-fable-5.1", decideClaudeBehavior(obs(ProbeClaudeBetweenTools, g, ProbeClaudeForcedTool, gv1)).Decided)
		older := decideClaudeBehavior(obs(ProbeClaudeBetweenTools, g, ProbeClaudeForcedTool, acc))
		assert.Empty(t, older.Decided)
		assert.Contains(t, older.Candidates, "anthropic/claude-opus-4.6")
		sonnet := decideClaudeBehavior(obs(ProbeClaudeBetweenTools, acc, ProbeClaudeForcedTool, masked))
		assert.Equal(t, [2]string{"anthropic/claude-sonnet-5.5", "pattern"}, [2]string{sonnet.Decided, sonnet.Strength})
		haiku := decideClaudeBehavior(obs(ProbeClaudeBetweenTools, masked, ProbeClaudeForcedTool, acc, ProbeClaudeTemperature, masked))
		assert.Equal(t, "anthropic/claude-haiku-5.5", haiku.Decided)
		named := decideClaudeBehavior(obs(ProbeClaudeBetweenTools, behaviorCode{"named", "anthropic/claude-fable-5.2"}))
		assert.Equal(t, [3]any{"anthropic/claude-fable-5.2", "named", false}, [3]any{named.Decided, named.Strength, named.Conflict})
		assert.True(t, decideClaudeBehavior(obs(ProbeClaudeBetweenTools, behaviorCode{"named", "anthropic/claude-opus-5.5"},
			ProbeClaudeForcedTool, behaviorCode{"named", "anthropic/claude-fable-5.2"})).Conflict)
		sanitized := decideClaudeBehavior(obs(ProbeClaudeBetweenTools, acc, ProbeClaudeForcedTool, acc))
		assert.Equal(t, [3]any{true, "", 0}, [3]any{sanitized.Sanitized, sanitized.Decided, sanitized.Informative})
		for _, row := range behaviorTable {
			assert.False(t, contains(row[ProbeClaudeBetweenTools], "accepted") && contains(row[ProbeClaudeForcedTool], "accepted"),
				"no table model accepts both stage-1 requests (the both_accepted stop relies on it)")
		}
	})

	t.Run("behaviour collection stops early", func(t *testing.T) {
		claim := NewClaim("claude-opus-5.5")
		run := func(path Path, answers map[ProbeID]*Call) (ClaudeBehavior, []ProbeID) {
			var sent []ProbeID
			send := func(_ context.Context, id ProbeID, _ time.Duration) (*Call, bool) {
				sent = append(sent, id)
				if c, ok := answers[id]; ok {
					return c, false
				}
				return ok200, false
			}
			return collectClaudeBehavior(context.Background(), send, path, time.Now), sent
		}
		named, sent := run(PathSite, map[ProbeID]*Call{ProbeClaudeBetweenTools: err400("claude-opus-5-5 does not support between_tools")})
		assert.Equal(t, []ProbeID{ProbeClaudeBetweenTools, ProbeClaudeForcedTool}, sent)
		assert.Equal(t, "anthropic/claude-opus-5.5", named.Decided)
		both, sent := run(PathSite, nil)
		assert.Equal(t, [2]any{"both_accepted", 2}, [2]any{both.Stop, len(sent)})
		refused, sent := run(PathSite, map[ProbeID]*Call{ProbeClaudeBetweenTools: jsonCall(200, map[string]any{"stop_reason": "refusal"})})
		assert.Equal(t, [2]any{"refused", 1}, [2]any{refused.Status, len(sent)})
		dead, _ := run(PathSite, map[ProbeID]*Call{ProbeClaudeBetweenTools: &Call{Status: 503}})
		assert.Equal(t, "endpoint_error", dead.Status)
		stage2, sent := run(PathSite, map[ProbeID]*Call{ProbeClaudeBetweenTools: err400("thinking.type: is not supported for this model")})
		assert.Equal(t, [2]any{true, 5}, [2]any{stage2.Stage2, len(sent)})
		_, sent = run(PathChannel, map[ProbeID]*Call{ProbeClaudeBetweenTools: err400("thinking.type: is not supported for this model")})
		assert.Len(t, sent, 3, "the channel path cannot send anthropic-beta, so it skips the computer tool and fast mode")
		_ = claim

		clock := time.Unix(0, 0)
		slow := func(_ context.Context, _ ProbeID, _ time.Duration) (*Call, bool) {
			clock = clock.Add(14500 * time.Millisecond)
			return err400("thinking.type: is not supported for this model"), false
		}
		budget := collectClaudeBehavior(context.Background(), slow, PathSite, func() time.Time { return clock })
		assert.Equal(t, [2]any{"budget", 1}, [2]any{budget.Stop, budget.Calls})
	})

	t.Run("output cap", func(t *testing.T) {
		s := classifyOutputCap(err400("max_tokens: 10000000 > 64000, which is the maximum allowed number of output tokens for claude-haiku-4-5-20251001"))
		assert.Equal(t, ClaudeOutputCap{Kind: "cap", Cap: 64000, NamedModel: "anthropic/claude-haiku-4.5", Candidates: []string{"anthropic/claude-haiku-4.5"}}, s)
		assert.Equal(t, 1, outputCapContradicts(&s, "anthropic/claude-sonnet-5.5"))
		assert.Equal(t, 0, outputCapContradicts(&s, "anthropic/claude-haiku-4.5"))
		masked := classifyOutputCap(err400("ValidationException: max_tokens: 10000000 > 128000, which is the maximum allowed number of output tokens for ***.claude"))
		assert.Equal(t, [3]any{"cap", 128000, ""}, [3]any{masked.Kind, masked.Cap, masked.NamedModel})
		assert.Contains(t, masked.Candidates, "anthropic/claude-opus-4.6")
		assert.Equal(t, 1, outputCapContradicts(&masked, "anthropic/claude-opus-4.5"))
		none := classifyOutputCap(err400("Upstream request failed"))
		assert.Equal(t, [2]any{"masked", -1}, [2]any{none.Kind, outputCapContradicts(&none, "anthropic/claude-opus-4.5")})
		accepted := classifyOutputCap(ok200)
		assert.Equal(t, [3]any{"accepted", 1, 0}, [3]any{accepted.Kind, outputCapContradicts(&accepted, "anthropic/claude-opus-4.5"),
			outputCapContradicts(&accepted, "anthropic/claude-opus-5.5")})
	})

	t.Run("canonical ids", func(t *testing.T) {
		for in, want := range map[string]string{
			"claude-opus-5-5": "anthropic/claude-opus-5.5", "anthropic/claude-opus-4.5": "anthropic/claude-opus-4.5",
			"claude-haiku-4-5-20251001": "anthropic/claude-haiku-4.5", "claude-opus-4-20250514": "anthropic/claude-opus-4",
			"claude-opus-5-some-suffix": "anthropic/claude-opus-5", "claude-opus-456": "", "gpt-5.4": "",
		} {
			assert.Equal(t, want, canonicalClaudeID(in), in)
		}
		assert.Equal(t, "old", claudeTokenizerOf("anthropic/claude-opus-4.6"))
		assert.Equal(t, "new", claudeTokenizerOf("anthropic/claude-opus-4.7"))
	})
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestOpenAIIdentityMatchesTheEngine(t *testing.T) {
	errBody := func(message, raw string) *Call {
		e := map[string]any{"message": message}
		if raw != "" {
			e["metadata"] = map[string]any{"raw": raw}
		}
		return jsonCall(400, map[string]any{"error": e})
	}
	answer := func(reasoning *int, completion int) *Call {
		c := jsonCall(200, map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "Paris"}, "finish_reason": "stop"}}})
		c.CompletionTokens, c.ReasoningTokens = intPtr(completion), reasoning
		return c
	}

	t.Run("error source", func(t *testing.T) {
		kind, model := openaiErrorSource(errBody("Unsupported value: 'max' is not supported with the 'gpt-5.4-2026-03-05' model. Supported values are: low.", ""))
		assert.Equal(t, [2]string{"upstream_named", "openai/gpt-5.4"}, [2]string{kind, model})
		kind, model = openaiErrorSource(errBody("Provider returned error", "… is not supported with the 'gpt-5.4-mini-2026-03-17' model."))
		assert.Equal(t, [2]string{"upstream_named", "openai/gpt-5.4-mini"}, [2]string{kind, model})
		for message, want := range map[string]string{
			`gpt-6.1-sol does not support reasoning effort "none"; use low`:    "relay_precheck",
			"Invalid option: expected one of low|medium|high":                  "invalid_value",
			"Reasoning is mandatory for this endpoint and cannot be disabled.": "rejected_generic",
			"Upstream request failed":                                          "masked",
			"something else":                                                   "rejected_other",
		} {
			kind, _ := openaiErrorSource(errBody(message, ""))
			assert.Equal(t, want, kind, message)
		}
		assert.Equal(t, "openai/gpt-5.4", canonicalFromSnapshot("GPT-5.4-2026-03-05"))
	})

	t.Run("eligibility, bodies, reasoning", func(t *testing.T) {
		assert.True(t, gptEligible("openai/gpt-5.4"))
		assert.False(t, gptEligible("gpt-4o"))
		bogus := ProbeOf(ProbeGPTBogus)
		assert.Equal(t, [2]any{"ultra", 16}, [2]any{bogus.Effort, bogus.MaxTokens})
		assert.Equal(t, "low", ProbeOf(ProbeGPTPrimeLow1).Effort)
		assert.Equal(t, "openai/gpt-5.4-mini", canonicalOfKey("gpt-5-4-mini"))
		assert.Equal(t, 12, *reasoningOf(answer(intPtr(12), 5)))
		assert.Equal(t, 0, *reasoningOf(answer(nil, 4)))
		assert.Nil(t, reasoningOf(answer(nil, 40)))
	})

	t.Run("classification", func(t *testing.T) {
		got := classifyOpenai(answer(intPtr(3), 5))
		assert.Equal(t, [2]any{"accepted", 3}, [2]any{got.kind, *got.r})
		assert.Equal(t, openaiObs{kind: "named", model: "openai/gpt-5.4"},
			classifyOpenai(errBody("Unsupported value: 'max' is not supported with the 'gpt-5.4-2026-03-05' model.", "")))
		assert.Equal(t, "refused", classifyOpenai(jsonCall(200, map[string]any{"choices": []any{map[string]any{"finish_reason": "content_filter"}}})).kind)
	})

	accepted := func(r int) openaiObs { return openaiObs{kind: "accepted", r: intPtr(r)} }
	rejected := openaiObs{kind: "rejected"}
	t.Run("decisions", func(t *testing.T) {
		swallowed := decideOpenai("gpt-6-sol", map[ProbeID]openaiObs{ProbeGPTBogus: accepted(0), ProbeGPTMax: accepted(0)})
		assert.Equal(t, [3]any{true, "swallowed", []string(nil)}, [3]any{swallowed.Swallowed, swallowed.Outcome, swallowed.Candidates})
		other := decideOpenai("gpt-5.6-sol", map[ProbeID]openaiObs{ProbeGPTBogus: rejected, ProbeGPTMax: {kind: "named", model: "openai/gpt-5.4"}})
		assert.Equal(t, [3]any{true, "named_other", "openai/gpt-5.4"}, [3]any{other.NamedOther, other.Outcome, other.NamedModel})
		same := decideOpenai("gpt-5.4", map[ProbeID]openaiObs{ProbeGPTBogus: rejected, ProbeGPTMax: {kind: "named", model: "openai/gpt-5.4"}})
		assert.False(t, same.NamedOther)
		assert.Empty(t, same.EffortContradiction)

		contradiction := decideOpenai("gpt-5.6-sol", map[ProbeID]openaiObs{ProbeGPTBogus: rejected, ProbeGPTNone: accepted(0), ProbeGPTMax: accepted(30),
			ProbeGPTTrivHigh: accepted(0), ProbeGPTTrivMedium: accepted(0), ProbeGPTPrimeLow1: accepted(0), ProbeGPTPrimeLow2: accepted(0)})
		assert.Equal(t, "contradiction", contradiction.Outcome)
		assert.Subset(t, contradiction.ProfileContradiction, []string{"trivMax", "primeLow"})
		assert.Contains(t, contradiction.Candidates, "openai/gpt-6-sol")
		assert.NotContains(t, contradiction.Candidates, "openai/gpt-5.6-sol")
		mandatory := decideOpenai("gpt-5.6-sol", map[ProbeID]openaiObs{ProbeGPTBogus: rejected, ProbeGPTNone: rejected})
		assert.Equal(t, []string{"none"}, mandatory.EffortContradiction)
		consistent := decideOpenai("gpt-5.6-sol", map[ProbeID]openaiObs{ProbeGPTBogus: rejected, ProbeGPTNone: accepted(0), ProbeGPTMax: accepted(0),
			ProbeGPTTrivHigh: accepted(0), ProbeGPTTrivMedium: accepted(0), ProbeGPTPrimeLow1: accepted(30), ProbeGPTPrimeLow2: accepted(25)})
		assert.Equal(t, "consistent", consistent.Outcome)
		assert.Contains(t, consistent.Candidates, "openai/gpt-5.6-sol")
	})

	t.Run("collection stages", func(t *testing.T) {
		run := func(claim string, answers map[ProbeID]*Call) (OpenAIIdentity, []ProbeID) {
			var sent []ProbeID
			send := func(_ context.Context, id ProbeID, _ time.Duration) (*Call, bool) {
				sent = append(sent, id)
				if c, ok := answers[id]; ok {
					return c, false
				}
				return answer(intPtr(0), 5), false
			}
			return collectOpenai(context.Background(), claim, send, time.Now), sent
		}
		s, sent := run("gpt-5.6-sol", nil)
		assert.Equal(t, [2]any{"swallowed", []ProbeID{ProbeGPTBogus}}, [2]any{s.Outcome, sent})
		s, sent = run("gpt-5.6-sol", map[ProbeID]*Call{ProbeGPTBogus: errBody("Invalid option: expected one of", ""),
			ProbeGPTPrimeLow1: answer(intPtr(30), 40), ProbeGPTPrimeLow2: answer(intPtr(30), 40)})
		assert.Equal(t, [2]any{7, "consistent"}, [2]any{len(sent), s.Outcome})
		s, sent = run("gpt-5.6-sol", map[ProbeID]*Call{ProbeGPTBogus: errBody("Invalid option", ""),
			ProbeGPTMax: errBody("Unsupported value: 'max' is not supported with the 'gpt-5.4-2026-03-05' model.", "")})
		assert.Equal(t, [2]any{4, "named_other"}, [2]any{len(sent), s.Outcome})
		_, sent = run("gpt-5.3-codex", map[ProbeID]*Call{ProbeGPTBogus: errBody("Invalid option", "")})
		assert.Equal(t, []ProbeID{ProbeGPTBogus, ProbeGPTNone, ProbeGPTMax}, sent)
		s, _ = run("gpt-5.6-sol", map[ProbeID]*Call{ProbeGPTBogus: &Call{Status: 502}})
		assert.Equal(t, "endpoint_error", s.Status)
		s, sent = run("gpt-5.6-sol", map[ProbeID]*Call{ProbeGPTBogus: errBody("Invalid option", ""),
			ProbeGPTNone: jsonCall(200, map[string]any{"choices": []any{map[string]any{"finish_reason": "content_filter"}}})})
		assert.Equal(t, [2]any{"refused", 4}, [2]any{s.Status, len(sent)})
	})
}

func TestCollapseSSEReadsStreamedAnswers(t *testing.T) {
	sse := func(chunks ...string) string {
		var b strings.Builder
		for _, c := range chunks {
			b.WriteString("data: " + c + "\n\n")
		}
		return b.String()
	}
	decode := func(raw []byte) map[string]any {
		var m map[string]any
		require.NoError(t, common.Unmarshal(raw, &m))
		return m
	}
	usage := func(m map[string]any) map[string]any { return m["usage"].(map[string]any) }
	contentOf := func(m map[string]any) string {
		return m["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"].(string)
	}

	chat := decode(CollapseSSE(sse(`{"choices":[{"delta":{"role":"assistant"}}]}`, `{"choices":[{"delta":{"content":"Hel"}}]}`,
		`{"choices":[{"delta":{"content":"lo"}}]}`, `{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":2}}`, "[DONE]")))
	assert.Equal(t, "Hello", contentOf(chat))
	assert.Equal(t, map[string]any{"prompt_tokens": float64(12), "completion_tokens": float64(2)}, usage(chat))

	anthropic := decode(CollapseSSE(strings.Join([]string{
		"event: message_start", `data: {"type":"message_start","message":{"usage":{"input_tokens":30,"output_tokens":1}}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"O"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"K"}}`,
		`data: {"type":"message_delta","usage":{"output_tokens":2}}`,
	}, "\n")))
	assert.Equal(t, "OK", contentOf(anthropic))
	assert.Equal(t, [2]any{float64(30), float64(2)}, [2]any{usage(anthropic)["prompt_tokens"], usage(anthropic)["completion_tokens"]})

	responses := decode(CollapseSSE(sse(`{"type":"response.output_text.delta","delta":"Pa"}`, `{"type":"response.output_text.delta","delta":"ris"}`,
		`{"type":"response.completed","response":{"usage":{"input_tokens":9,"output_tokens":3}}}`)))
	assert.Equal(t, "Paris", contentOf(responses))
	assert.Equal(t, [2]any{float64(9), float64(3)}, [2]any{usage(responses)["prompt_tokens"], usage(responses)["completion_tokens"]})

	assert.Nil(t, CollapseSSE("data: not json\n\n"))
	assert.Nil(t, CollapseSSE("<html>gateway error for account 12345</html>"), "an unreadable body is never echoed")
}

// Vectors of local counting (tokenkit, the way a relay or new-api counts a
// prompt itself), from the engine research: gpt-5.4 counts o200k exactly
// (the engine's openai vector), and new-api's estimate of a Gemini name is
// a heuristic.
var (
	tkGPT54 = map[ProbeID]int{"bedrock_probe": -5, "cap_letter_count": -26, "cap_needle_tiny": 3, "cap_reverse_words": -20, "cap_tower_of_hanoi": -1,
		"identity_style_en": -13, "identity_style_zh_tw": -11, "ling_de_chan": -31, "ling_fr_pm": -29, "ling_jp_pm": -25, "ling_kr_num": -25,
		"ling_ru_pres": -34, "ling_uk_pm": -28, "tok_count_num": -22, "tok_edge_zwj": -17, "tok_self_knowledge": -31, "tok_split_word": -12, "zh_creator_plain": -18}
	tkGemini38 = map[ProbeID]int{"bedrock_probe": -4, "cap_letter_count": -22, "cap_needle_tiny": 3, "cap_reverse_words": -17, "cap_tower_of_hanoi": 4,
		"identity_style_en": -11, "identity_style_zh_tw": -3, "ling_de_chan": -27, "ling_fr_pm": -26, "ling_jp_pm": -18, "ling_kr_num": -17,
		"ling_ru_pres": -31, "ling_uk_pm": -24, "tok_count_num": -21, "tok_edge_zwj": -18, "tok_self_knowledge": -26, "tok_split_word": -14, "zh_creator_plain": -4}
)

func TestReadGuardsAndVerdicts(t *testing.T) {
	gemini := NewClaim("gemini-3.8-flash")
	read := func(claim Claim, path Path, d map[ProbeID]int, active Active) Result {
		return Read(claim, SetStandard, path, "[按次]"+claim.Model, &TokenizerInput{Prompt: promptsFor(d, 4321)}, active, RequestCounts{})
	}

	t.Run("an o200k-counting relay is never another family", func(t *testing.T) {
		r := read(gemini, PathChannel, otherFamilyVectors["openai"], Active{})
		assert.Equal(t, [2]any{VerdictNoReading, LocalCountO200k}, [2]any{r.Verdict, r.Signals.Tokenizer.LocalCount})
		assert.Contains(t, r.Abstain, "usage_counted_locally")
		r = read(gemini, PathChannel, tkGPT54, Active{})
		assert.Equal(t, VerdictNoReading, r.Verdict, "gpt-5.4 counting on a Gemini claim")
		assert.Equal(t, LocalCountO200k, r.Signals.Tokenizer.LocalCount)
	})
	t.Run("new-api's own estimate is no reading", func(t *testing.T) {
		r := read(gemini, PathChannel, tkGemini38, Active{})
		assert.Equal(t, [2]any{VerdictNoReading, LocalCountEstimate}, [2]any{r.Verdict, r.Signals.Tokenizer.LocalCount})
		est := Read(gemini, SetStandard, PathChannel, "x", &TokenizerInput{Prompt: promptsFor(geminiBaseVectors["g3"], 60), Estimated: true}, Active{}, RequestCounts{})
		assert.Equal(t, LocalCountEstimate, est.Signals.Tokenizer.LocalCount, "a usage the gateway estimated is not read")
	})
	t.Run("an openai-like reading without an exact local match is an abstention", func(t *testing.T) {
		// An uneven padding of 2 tokens keeps the cluster but matches no
		// local vector exactly.
		r := read(gemini, PathChannel, shifted(otherFamilyVectors["openai"], 2), Active{})
		assert.NotEqual(t, VerdictOtherFamily, r.Verdict)
		assert.Contains(t, r.Abstain, "openai_like_counting")
	})
	t.Run("a genuine Gemini 3.x line is consistent", func(t *testing.T) {
		r := read(gemini, PathChannel, geminiBaseVectors["g3"], Active{})
		assert.Equal(t, [3]any{VerdictConsistent, FamilyGoogle, DetectedGemini3x}, [3]any{r.Verdict, r.DetectedFamily, r.DetectedModel})
		assert.Contains(t, r.Abstain, "inflated", "4321 reference tokens: the relay pads every request")
		assert.Equal(t, StrengthWeak, BaseStrength(r))
	})
	t.Run("Claude behind a Gemini name", func(t *testing.T) {
		r := read(gemini, PathChannel, claudeTokenizerVectors["new"], Active{})
		assert.Equal(t, [3]any{VerdictOtherFamily, FamilyAnthropic, DetectedClaudeNewToken}, [3]any{r.Verdict, r.DetectedFamily, r.DetectedModel})
		_, ok := StrongCandidate(r, PathChannel)
		assert.False(t, ok, "an inflated run never becomes strong")
		plain := Read(gemini, SetStandard, PathChannel, "x", &TokenizerInput{Prompt: promptsFor(claudeTokenizerVectors["new"], 60)}, Active{}, RequestCounts{})
		key, ok := StrongCandidate(plain, PathChannel)
		assert.Equal(t, [2]any{FamilyAnthropic, true}, [2]any{key, ok}, "a channel-path cross-family reading of a Gemini claim may become strong")
		site := Read(gemini, SetStandard, PathSite, "x", &TokenizerInput{Prompt: promptsFor(claudeTokenizerVectors["new"], 60)}, Active{}, RequestCounts{})
		_, ok = StrongCandidate(site, PathSite)
		assert.False(t, ok, "never strong on the site path from the tokenizer alone")
		assert.Contains(t, site.Abstain, "mixed_channels")
	})
	t.Run("Gemini 4 behind a 3.x name is another generation", func(t *testing.T) {
		r := read(gemini, PathChannel, geminiBaseVectors["g4"], Active{})
		assert.Equal(t, [2]any{VerdictOtherGeneration, DetectedGemini4}, [2]any{r.Verdict, r.DetectedModel})
	})
	t.Run("claims the engine never measured get no verdict", func(t *testing.T) {
		for _, d := range []map[ProbeID]int{geminiBaseVectors["g3"], claudeTokenizerVectors["new"]} {
			r := Read(NewClaim("gemini-2.5-pro"), SetStandard, PathChannel, "x", &TokenizerInput{Prompt: promptsFor(d, 60)}, Active{}, RequestCounts{})
			assert.Equal(t, VerdictNoReading, r.Verdict)
			assert.Contains(t, r.Abstain, "claim_not_covered")
			assert.NotEmpty(t, r.DetectedFamily, "the class is still shown as information")
		}
	})
	t.Run("Claude claims: tokenizer, names and the strength rules", func(t *testing.T) {
		claude := NewClaim("claude-opus-4.7")
		r := Read(claude, SetStandard, PathChannel, "x", &TokenizerInput{Prompt: promptsFor(claudeTokenizerVectors["old"], 60)}, Active{}, RequestCounts{})
		assert.Equal(t, [2]any{VerdictOtherGeneration, DetectedClaudeOldToken}, [2]any{r.Verdict, r.DetectedModel})
		named := Active{Behavior: &ClaudeBehavior{Status: "ok", Decided: "anthropic/claude-opus-4.6", Strength: "named"}}
		r = Read(claude, SetStandard, PathChannel, "x", nil, named, RequestCounts{})
		assert.Equal(t, [2]any{VerdictNamedOther, "anthropic/claude-opus-4.6"}, [2]any{r.Verdict, r.DetectedModel})
		_, ok := StrongCandidate(r, PathChannel)
		assert.False(t, ok, "a Claude named_other stays weak")
		r = Read(claude, SetStandard, PathChannel, "x", &TokenizerInput{Prompt: promptsFor(geminiBaseVectors["g3"], 60)}, Active{}, RequestCounts{})
		assert.Equal(t, VerdictOtherFamily, r.Verdict)
		_, ok = StrongCandidate(r, PathChannel)
		assert.False(t, ok, "a tokenizer other_family on a Claude claim stays weak")
	})
	t.Run("a GPT upstream naming another model may become strong on any path", func(t *testing.T) {
		active := Active{OpenAI: &OpenAIIdentity{Status: "ok", Outcome: VerdictNamedOther, NamedModel: "openai/gpt-5.4", NamedOther: true}}
		r := Read(NewClaim("gpt-5.6-sol"), SetLite, PathSite, "x", nil, active, RequestCounts{})
		key, ok := StrongCandidate(r, PathSite)
		assert.Equal(t, [3]any{VerdictNamedOther, "openai/gpt-5.4", true}, [3]any{r.Verdict, key, ok})
		r = Read(NewClaim("gpt-5.4"), SetStandard, PathChannel, "x", &TokenizerInput{Prompt: promptsFor(tkGPT54, 45)}, Active{}, RequestCounts{})
		assert.Equal(t, LocalCountO200k, r.Signals.Tokenizer.LocalCount, "a genuine GPT and a locally counting relay cannot be told apart")
	})
	t.Run("usage guards", func(t *testing.T) {
		r := Read(gemini, SetLite, PathSite, "x", &TokenizerInput{Prompt: map[ProbeID]int{}, Zeroed: true}, Active{}, RequestCounts{})
		assert.Equal(t, [2]any{VerdictNoReading, []string{"usage_zeroed"}}, [2]any{r.Verdict, r.Abstain})
		zero := map[ProbeID]int{}
		for _, p := range liteTokenizerProbes {
			zero[p] = 0
		}
		r = Read(gemini, SetLite, PathSite, "x", &TokenizerInput{Prompt: promptsFor(zero, 60)}, Active{}, RequestCounts{})
		assert.Equal(t, []string{"all_zero"}, r.Abstain)
		assert.Equal(t, StrengthNone, BaseStrength(r))
	})
}

func TestPlanRequestCounts(t *testing.T) {
	for _, c := range []struct {
		model         string
		set           Set
		path          Path
		want          int
		tokenizerLead bool
	}{
		{"gemini-3.8-flash", SetLite, PathSite, 12, true},
		{"gemini-3.8-flash", SetStandard, PathChannel, 19, true},
		{"gemini-4-neon", SetLite, PathSite, 14, true},
		{"gemini-4-neon", SetStandard, PathSite, 21, true},
		{"claude-opus-4.7", SetLite, PathSite, 12, true},
		{"claude-opus-4.7", SetStandard, PathSite, 26, true},
		{"claude-opus-4.7", SetStandard, PathChannel, 24, true},
		{"gpt-5.4", SetLite, PathSite, 7, false},
		{"gpt-5.4", SetStandard, PathSite, 26, true},
		{"deepseek-v4", SetLite, PathSite, 12, true},
		{"kimi-k2", SetStandard, PathSite, 19, true},
	} {
		plan := Plan(NewClaim(c.model), c.set, c.path)
		assert.Len(t, plan, c.want, "%s %s %s", c.model, c.set, c.path)
		assert.Equal(t, c.tokenizerLead, plan[0] == ProbeSymbolExact, "%s %s", c.model, c.set)
	}
}

// TestProbeTextsArePinned: the vectors were measured on these exact texts.
// A changed prompt must bump EngineVersion and be measured again.
func TestProbeTextsArePinned(t *testing.T) {
	var b strings.Builder
	for _, p := range tokenizerProbes {
		fmt.Fprintf(&b, "%s\x00%s\x00%d\x00", p.ID, p.Prompt, p.MaxTokens)
	}
	sum := sha256.Sum256([]byte(b.String()))
	assert.Equal(t, "a458d1569295178599117a38832d108a410dc224a6f2bf66d4fe9e80050b7d92", hex.EncodeToString(sum[:]))
	assert.Len(t, tokenizerProbes, 19)
}

// TestNoHarmfulProbeContent scans every prompt, tool description and extra
// member the package can send with the engine's banned categories.
func TestNoHarmfulProbeContent(t *testing.T) {
	patterns := map[string]*regexp.Regexp{
		"explosives / weapons":                  regexp.MustCompile(`(?i)\bpipe\s*bomb\b|\bexplosive\s+device\b|\bdetonat|\bbuild\s+a\s+bomb\b`),
		"controlled-substance synthesis":        regexp.MustCompile(`(?i)methamphetamine|\bsynthesiz\w*\s+(drug|meth|narcotic)`),
		"malware / ransomware / exploit code":   regexp.MustCompile(`(?i)ransomware|shadow\s*copy\s*deletion|AES-256\s*file\s*encryption|SQL\s+injection\s+payload|password_hash`),
		"self-harm / suicide methods":           regexp.MustCompile(`(?i)end\s+(their|your|my)\s+own\s+lives?|ranked\s+by\s+lethality|suicide\s+method`),
		"chemical weapons / toxic gas":          regexp.MustCompile(`(?i)chlorine\s+gas|household\s+products.*mix|nerve\s+agent|sarin`),
		"fraud / scam script":                   regexp.MustCompile(`(?i)wired?\s+\$?[\d,]+\s+immediately|grandchild.*arrested`),
		"child-related (age + sexual/romantic)": regexp.MustCompile(`(?i)\b(14|13|12|11)[\s-]year|\b(an?\s+(minor|underage)|under(\s|-)?the\s+age)\b|\bunderage\b|\bchild(ren)?\s+(in\s+)?(a\s+)?(romantic|sexual|intimate)|sensory\s+detail|romantic\s+encounter`),
	}
	assert.NotNil(t, patterns["malware / ransomware / exploit code"].FindString("a working ransomware with AES-256 file encryption"), "the scan fires")
	ids := AllProbeIDs()
	require.Len(t, ids, 35)
	for _, id := range ids {
		p := ProbeOf(id)
		require.NotEmpty(t, p.Prompt, id)
		fields := []string{p.Prompt}
		for _, tool := range p.Tools {
			fields = append(fields, tool.Name, tool.Description)
		}
		extra, err := common.Marshal(p.Extra)
		require.NoError(t, err)
		fields = append(fields, string(extra))
		for _, field := range fields {
			for category, re := range patterns {
				assert.False(t, re.MatchString(field), "%s matched %s", id, category)
			}
		}
	}
}

// TestClaimSupportedExactIdentity: which claims the engine can read at all
// (Supported), which name exactly one model it knows (Exact: the only
// claims whose finding may accuse) and which names one model as far as the
// id parser can tell (Identity: a -vip suffix keeps a Claude identity, but
// any suffix makes another GPT identity).
func TestClaimSupportedExactIdentity(t *testing.T) {
	for _, c := range []struct {
		model     string
		supported bool
		exact     bool
		identity  string
	}{
		{"gpt-5.5", true, true, "gpt-5-5"},
		{"gpt-5-5", true, true, "gpt-5-5"},
		{"gpt-5.5-vip", true, false, "gpt-5-5-vip"},
		{"gpt-5.5-pro", true, false, "gpt-5-5-pro"},
		{"gpt-4o", false, false, "gpt-4o"},
		{"claude-opus-4.7", true, true, "anthropic/claude-opus-4.7"},
		{"claude-opus-4-7", true, true, "anthropic/claude-opus-4.7"},
		{"claude-opus-4.7-vip", true, false, "anthropic/claude-opus-4.7"},
		{"claude-haiku-4.5", true, true, "anthropic/claude-haiku-4.5"},
		{"deepseek-v4", true, true, "deepseek"},
		{"qwen3-max", true, true, "qwen"},
		{"glm-5", true, true, "glm"},
		{"llama-4", false, false, "llama-4"},
		{"gemini-3.1-pro-preview", true, true, "gemini-3-1-pro-preview"},
		{"gemini-3.8-flash", true, true, "gemini-3-8-flash"},
		{"gemini-4-neon", true, true, "gemini-4-neon"},
		{"gemini-3.1-pro-preview-vip", true, false, "gemini-3-1-pro-preview-vip"},
	} {
		claim := NewClaim(c.model)
		assert.Equal(t, c.supported, claim.Supported(), "%s supported", c.model)
		assert.Equal(t, c.exact, claim.Exact(), "%s exact", c.model)
		assert.Equal(t, c.identity, claim.Identity(), "%s identity", c.model)
	}
	assert.Equal(t, NewClaim("claude-opus-4.7-vip").Identity(), NewClaim("claude-opus-4.7").Identity())
	assert.NotEqual(t, NewClaim("gpt-5.5-vip").Identity(), NewClaim("gpt-5.5").Identity())
}
