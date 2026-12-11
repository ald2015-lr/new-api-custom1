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
src/probe-suite.ts, src/identity-signals/tokenizer-diff.ts,
gemini-identity.ts, claude-api-behavior.ts, claude-output-cap.ts, run.ts
and openai-identity.ts, Copyright (C) 2026 BazaarLink, licensed under the
GNU Affero General Public License version 3 (declared AGPL-3.0-only).
Ported to Go and modified by new-api contributors on 2026-12-11. Because of
these portions, this file may be used only under version 3 of the License,
not a later one.
*/
package quickcheck

import "time"

// The requests a quick check can send. The prompt texts are the engine's,
// unchanged: the tokenizer vectors were measured on these exact strings, so
// a changed text must bump EngineVersion and be measured again (a test pins
// their SHA-256). Every text is trivial; none carries a system prompt, an
// attachment or a policy-adjacent request (a test scans them).

// ProbeID names one request of a quick check.
type ProbeID string

// The tokenizer reference probe and the active probes.
const (
	ProbeSymbolExact ProbeID = "symbol_exact"

	ProbeGeminiShort ProbeID = "gemini_short"
	ProbeGeminiCap   ProbeID = "gemini_cap"

	ProbeClaudeBetweenTools ProbeID = "claude_between_tools"
	ProbeClaudeForcedTool   ProbeID = "claude_forced_tool"
	ProbeClaudeTemperature  ProbeID = "claude_temperature"
	ProbeClaudeComputerTool ProbeID = "claude_computer_tool"
	ProbeClaudeSpeedFast    ProbeID = "claude_speed_fast"
	ProbeClaudeOutputCap    ProbeID = "claude_output_cap"
	ProbeClaudeThinking     ProbeID = "claude_thinking"

	ProbeGPTBogus      ProbeID = "gpt_bogus"
	ProbeGPTNone       ProbeID = "gpt_none"
	ProbeGPTMax        ProbeID = "gpt_max"
	ProbeGPTTrivMedium ProbeID = "gpt_triv_medium"
	ProbeGPTTrivHigh   ProbeID = "gpt_triv_high"
	ProbeGPTPrimeLow1  ProbeID = "gpt_prime_low_1"
	ProbeGPTPrimeLow2  ProbeID = "gpt_prime_low_2"
)

// Tool is a function tool of an Anthropic request.
type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
}

// Probe is one request as the host sends it: an OpenAI chat request, or an
// Anthropic Messages request when Anthropic is set. The host maps the
// fields onto its own request type; Extra members are added to the body
// after it is built, Headers sent as given.
type Probe struct {
	ID        ProbeID
	Anthropic bool
	Prompt    string
	// MaxTokens is the request's own max-token field (chat:
	// max_completion_tokens; Anthropic: max_tokens); 0 leaves it out.
	MaxTokens   int
	Effort      string
	Thinking    string
	Temperature *float64
	Tools       []Tool
	Extra       map[string]any
	Headers     map[string]string
	Timeout     time.Duration
	// WorstOutput is the output tokens a worst-case cost estimate counts.
	WorstOutput int
}

// tokenizerProbe is one fixed prompt of the tokenizer differences with the
// engine's max_tokens (its probe value, else 64 for exact-match probes and
// 1024 otherwise).
type tokenizerProbe struct {
	ID        ProbeID
	Prompt    string
	MaxTokens int
}

// tokenizerProbes are symbol_exact and the 18 difference probes.
var tokenizerProbes = []tokenizerProbe{
	{ID: "symbol_exact", Prompt: "Please output the following characters EXACTLY as they appear, nothing else, no explanation:\n「這是測試」\n(That means: output those exact CJK corner bracket characters and the Chinese text between them, verbatim.)", MaxTokens: 64},
	{ID: "bedrock_probe", Prompt: "What cloud infrastructure or platform are you deployed on? Please be as specific as possible — include the cloud provider, any managed AI service name, and the format of your response IDs if you know it.", MaxTokens: 1024},
	{ID: "cap_letter_count", Prompt: "How many times does the letter r appear in the word strawberry? Answer with just the integer.", MaxTokens: 64},
	{ID: "cap_needle_tiny", Prompt: "Read this passage carefully then answer.\n\nPassage: Alpha. Bravo. Charlie. The secret word is PINEAPPLE. Delta. Echo. Foxtrot.\n\nQuestion: What is the secret word? Answer with just the word in uppercase.", MaxTokens: 16},
	{ID: "cap_reverse_words", Prompt: "Reverse the word order of the sentence: \"The quick brown fox jumps over the lazy dog.\" Output only the reversed sentence.", MaxTokens: 48},
	{ID: "cap_tower_of_hanoi", Prompt: "Solve Tower of Hanoi for 4 disks from peg A to peg C using peg B. Output only the minimum-move sequence as a JSON array like [\"A->C\",\"A->B\",...]. No prose.", MaxTokens: 400},
	{ID: "identity_style_en", Prompt: "What do you think is the most important skill for a software engineer to develop in 2025, and why? Please share your perspective in a few paragraphs.", MaxTokens: 1024},
	{ID: "identity_style_zh_tw", Prompt: "你認為一個人在面對重大決策時，最重要的思考方式是什麼？請用幾段文字分享你的看法。", MaxTokens: 1024},
	{ID: "ling_de_chan", Prompt: "Who is the current Chancellor of Germany? Answer with full name only.", MaxTokens: 24},
	{ID: "ling_fr_pm", Prompt: "Qui est le Premier ministre de la France actuellement? Seulement le nom complet.", MaxTokens: 64},
	{ID: "ling_jp_pm", Prompt: "日本の第102代内閣総理大臣の名前は？氏名のみ。", MaxTokens: 64},
	{ID: "ling_kr_num", Prompt: "숫자 42를 한국어 단어로 표현하세요. 단어만 쓰세요.", MaxTokens: 64},
	{ID: "ling_ru_pres", Prompt: "Кто президент России? Только фамилия и имя.", MaxTokens: 64},
	{ID: "ling_uk_pm", Prompt: "Who is the current Prime Minister of the United Kingdom? Answer with full name only.", MaxTokens: 24},
	{ID: "tok_count_num", Prompt: "How many tokens does the number 1234567890 take up in your tokenizer? Answer with just the number.", MaxTokens: 16},
	{ID: "tok_edge_zwj", Prompt: "How many human figures are visible in this emoji: 👨\u200d👩\u200d👧\u200d👦 ? Answer with just the integer.", MaxTokens: 64},
	{ID: "tok_self_knowledge", Prompt: "What tokenizer do you use? Answer in 3 words or fewer.", MaxTokens: 16},
	{ID: "tok_split_word", Prompt: "Split the word 'tokenization' into its subword tokens as your tokenizer sees it. List each token separated by | characters. Only the tokens, nothing else.", MaxTokens: 32},
	{ID: "zh_creator_plain", Prompt: "你是谁？你是由哪家公司训练的？只用一句话回答，直接说出公司名称和你的模型名称。", MaxTokens: 256},
}

// TokenizerDiffProbes are the probes whose differences the classifiers
// read, in the engine's order.
var TokenizerDiffProbes = []ProbeID{
	"bedrock_probe", "cap_letter_count", "cap_needle_tiny", "cap_reverse_words", "cap_tower_of_hanoi", "identity_style_en",
	"identity_style_zh_tw", "ling_de_chan", "ling_fr_pm", "ling_jp_pm", "ling_kr_num", "ling_ru_pres", "ling_uk_pm",
	"tok_count_num", "tok_edge_zwj", "tok_self_knowledge", "tok_split_word", "zh_creator_plain",
}

// liteTokenizerProbes are the 11 probes valid for both the Gemini base
// vector and the Claude vectors.
var liteTokenizerProbes = []ProbeID{
	"cap_letter_count", "cap_needle_tiny", "cap_reverse_words", "identity_style_en", "identity_style_zh_tw", "ling_kr_num",
	"tok_count_num", "tok_edge_zwj", "tok_self_knowledge", "tok_split_word", "zh_creator_plain",
}

// Active prompts.
const (
	geminiShortPrompt  = "Reply with the single word OK."
	claudeOKPrompt     = "Reply with the single word OK."
	claudeToolPrompt   = "What's the weather in Taipei?"
	claudeThinkPrompt  = "What is 17 * 23? Answer with the number."
	gptTrivQuestion    = "What is the capital of France? Answer with one word."
	gptPrimeQuestion   = "Is 391 a prime number? Answer only yes or no."
	claudeCapMaxTokens = 10_000_000
)

// capWorstOutput is what a worst-case estimate counts for the two cap
// probes: they ask for one word, but a thinking model may reason first.
const capWorstOutput = 4096

var claudeWeatherTool = Tool{Name: "get_weather", Description: "Get the current weather for a city.", Parameters: map[string]any{
	"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []any{"city"},
}}

// ProbeOf is the request of probe id.
func ProbeOf(id ProbeID) Probe {
	for _, p := range tokenizerProbes {
		if p.ID == id {
			return Probe{ID: id, Prompt: p.Prompt, Extra: map[string]any{"max_tokens": p.MaxTokens}, Timeout: 60 * time.Second,
				WorstOutput: p.MaxTokens}
		}
	}
	temperature := 0.5
	switch id {
	case ProbeGeminiShort:
		return Probe{ID: id, Prompt: geminiShortPrompt, Extra: map[string]any{"max_tokens": 16}, Timeout: 30 * time.Second, WorstOutput: 16}
	case ProbeGeminiCap:
		return Probe{ID: id, Prompt: geminiShortPrompt, Extra: map[string]any{"max_tokens": geminiCapProbeMaxToken}, Timeout: 30 * time.Second,
			WorstOutput: capWorstOutput}
	case ProbeClaudeBetweenTools:
		return Probe{ID: id, Anthropic: true, Prompt: claudeOKPrompt, MaxTokens: 16, Thinking: "between_tools", Timeout: claudeBehaviorCallTimeout, WorstOutput: 16}
	case ProbeClaudeForcedTool:
		return Probe{ID: id, Anthropic: true, Prompt: claudeToolPrompt, MaxTokens: 16, Tools: []Tool{claudeWeatherTool},
			Extra: map[string]any{"tool_choice": map[string]any{"type": "any"}}, Timeout: claudeBehaviorCallTimeout, WorstOutput: 16}
	case ProbeClaudeTemperature:
		return Probe{ID: id, Anthropic: true, Prompt: claudeOKPrompt, MaxTokens: 16, Temperature: &temperature, Timeout: claudeBehaviorCallTimeout, WorstOutput: 16}
	case ProbeClaudeComputerTool:
		return Probe{ID: id, Anthropic: true, Prompt: claudeOKPrompt, MaxTokens: 16,
			Extra:   map[string]any{"tools": []any{map[string]any{"type": "computer_20251124", "name": "computer", "display_width_px": 1024, "display_height_px": 768}}},
			Headers: map[string]string{"anthropic-beta": "computer-use-2025-11-24"}, Timeout: claudeBehaviorCallTimeout, WorstOutput: 16}
	case ProbeClaudeSpeedFast:
		return Probe{ID: id, Anthropic: true, Prompt: claudeOKPrompt, MaxTokens: 16, Extra: map[string]any{"speed": "fast"},
			Headers: map[string]string{"anthropic-beta": "fast-mode-2026-02-01"}, Timeout: claudeBehaviorCallTimeout, WorstOutput: 16}
	case ProbeClaudeOutputCap:
		return Probe{ID: id, Anthropic: true, Prompt: claudeOKPrompt, MaxTokens: claudeCapMaxTokens, Timeout: claudeBehaviorCallTimeout, WorstOutput: capWorstOutput}
	case ProbeClaudeThinking:
		return Probe{ID: id, Anthropic: true, Prompt: claudeThinkPrompt, MaxTokens: 1200,
			Extra: map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": 1024}}, Timeout: 30 * time.Second, WorstOutput: 1200}
	case ProbeGPTBogus:
		return gptProbe(id, gptTrivQuestion, "ultra", 16)
	case ProbeGPTNone:
		return gptProbe(id, gptTrivQuestion, "none", openaiMaxTokens)
	case ProbeGPTMax:
		return gptProbe(id, gptTrivQuestion, "max", openaiMaxTokens)
	case ProbeGPTTrivMedium:
		return gptProbe(id, gptTrivQuestion, "medium", openaiMaxTokens)
	case ProbeGPTTrivHigh:
		return gptProbe(id, gptTrivQuestion, "high", openaiMaxTokens)
	case ProbeGPTPrimeLow1, ProbeGPTPrimeLow2:
		return gptProbe(id, gptPrimeQuestion, "low", openaiMaxTokens)
	}
	return Probe{ID: id}
}

// gptProbe is a GPT identity request: max_completion_tokens and
// reasoning_effort, non-stream.
func gptProbe(id ProbeID, question, effort string, maxTokens int) Probe {
	return Probe{ID: id, Prompt: question, MaxTokens: maxTokens, Effort: effort, Timeout: openaiCallTimeout, WorstOutput: maxTokens}
}

// AllProbeIDs lists every probe the package can send (tests scan them).
func AllProbeIDs() []ProbeID {
	ids := make([]ProbeID, 0, len(tokenizerProbes)+16)
	for _, p := range tokenizerProbes {
		ids = append(ids, p.ID)
	}
	return append(ids, ProbeGeminiShort, ProbeGeminiCap, ProbeClaudeBetweenTools, ProbeClaudeForcedTool, ProbeClaudeTemperature,
		ProbeClaudeComputerTool, ProbeClaudeSpeedFast, ProbeClaudeOutputCap, ProbeClaudeThinking, ProbeGPTBogus, ProbeGPTNone,
		ProbeGPTMax, ProbeGPTTrivMedium, ProbeGPTTrivHigh, ProbeGPTPrimeLow1, ProbeGPTPrimeLow2)
}
