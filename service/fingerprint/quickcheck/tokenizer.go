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
src/identity-signals/tokenizer-diff.ts, claude-tokenizer-class.ts and
gemini-identity.ts, Copyright (C) 2026 BazaarLink, licensed under the GNU
Affero General Public License version 3 (declared AGPL-3.0-only). Ported to
Go and modified by new-api contributors on 2026-12-11. Because of these
portions, this file may be used only under version 3 of the License, not a
later one.
*/
package quickcheck

import (
	"cmp"
	"math"
	"slices"
)

// Tokenizer differences: a relay (or the chat template) adds a roughly
// constant number of tokens to every request of a run, so prompt_tokens of
// a probe minus prompt_tokens of the reference probe cancels it and leaves
// how the real tokenizer splits the two fixed texts. The reference vectors
// were measured on the exact prompt texts of probes.go.

// TokenizerDiffVersion is the engine's TOKENIZER_DIFF_VERSION.
const TokenizerDiffVersion = 1

// inflatedAbove: above this the reference prompt (a few dozen tokens by
// itself) was clearly padded by the relay.
const inflatedAbove = 1000

// TokenizerDiff is the run's prompt-token differences against symbol_exact.
type TokenizerDiff struct {
	// RefTokens is prompt_tokens of the reference probe; 0 when unavailable.
	RefTokens int
	// Inflated: RefTokens > 1000, the relay padded every request.
	Inflated bool
	// D is probe → prompt_tokens(probe) − RefTokens.
	D map[ProbeID]int
}

// AnalyzeTokenizerDiff takes the positive prompt-token counts of the probes
// that answered (probe → count) and returns the differences of the listed
// probes against the reference.
func AnalyzeTokenizerDiff(prompt map[ProbeID]int) TokenizerDiff {
	ref := prompt[ProbeSymbolExact]
	if ref <= 0 {
		return TokenizerDiff{D: map[ProbeID]int{}}
	}
	d := map[ProbeID]int{}
	for _, id := range TokenizerDiffProbes {
		if t, ok := prompt[id]; ok && t > 0 {
			d[id] = t - ref
		}
	}
	return TokenizerDiff{RefTokens: ref, Inflated: ref > inflatedAbove, D: d}
}

// ---------------------------------------------------------------------------
// Claude tokenizer generation
// ---------------------------------------------------------------------------

// claudeTokenizerVectors are the two Claude tokenizers: the old one
// (haiku-4.5, sonnet-4.5, opus-4.5, opus-4.6, sonnet-4.6) and the one
// introduced with opus-4.7.
var claudeTokenizerVectors = map[string]map[ProbeID]int{
	"old": {
		"cap_letter_count": -29, "cap_needle_tiny": 6, "cap_reverse_words": -22, "identity_style_en": -15, "identity_style_zh_tw": -6, "ling_de_chan": -35, "ling_fr_pm": -28, "ling_jp_pm": -22,
		"ling_kr_num": -16, "ling_ru_pres": -32, "ling_uk_pm": -32, "tok_count_num": -24, "tok_edge_zwj": -16, "tok_self_knowledge": -33, "tok_split_word": -14, "zh_creator_plain": -7,
	},
	"new": {
		"cap_letter_count": -43, "cap_needle_tiny": 15, "cap_reverse_words": -27, "identity_style_en": -27, "identity_style_zh_tw": -28, "ling_de_chan": -47, "ling_fr_pm": -41, "ling_jp_pm": -44,
		"ling_kr_num": -38, "ling_ru_pres": -53, "ling_uk_pm": -42, "tok_count_num": -38, "tok_edge_zwj": -29, "tok_self_knowledge": -47, "tok_split_word": -19, "zh_creator_plain": -29,
	},
}

// claudeTokenizerModels are the canonical models per tokenizer: the Claude
// claims the engine measured.
var claudeTokenizerModels = map[string][]string{
	"old": {"anthropic/claude-haiku-4.5", "anthropic/claude-sonnet-4.5", "anthropic/claude-opus-4.5", "anthropic/claude-opus-4.6", "anthropic/claude-sonnet-4.6"},
	"new": {
		"anthropic/claude-opus-4.7", "anthropic/claude-opus-4.8", "anthropic/claude-opus-5", "anthropic/claude-sonnet-5", "anthropic/claude-fable-5",
		"anthropic/claude-fable-5.1", "anthropic/claude-fable-5.2", "anthropic/claude-opus-5.5", "anthropic/claude-sonnet-5.5", "anthropic/claude-haiku-5.5",
	},
}

// claudeTokenizerOf is the tokenizer a canonical Claude model uses: old for
// the 4.5 and 4.6 generations, new from 4.7 on.
func claudeTokenizerOf(canonical string) string {
	if slices.Contains(claudeTokenizerModels["old"], canonical) {
		return "old"
	}
	return "new"
}

const (
	claudeMinEvaluated = 8
	claudeMinShare     = 0.8
)

// ClaudeTokenizerClass is which Claude tokenizer the differences match.
type ClaudeTokenizerClass struct {
	Tokenizer string `json:"tokenizer"` // old | new | ""
	// Reason is why there is no class: too_few, all_zero, mixed, not_claude.
	Reason    string `json:"reason"`
	Evaluated int    `json:"evaluated"`
	OldHits   int    `json:"old_hits"`
	NewHits   int    `json:"new_hits"`
}

// ClassifyClaudeTokenizer compares the differences with both vectors:
// at least 8 probes, at least 80 % exact equality with one vector and at
// most one hit of the other, no offset tolerance.
func ClassifyClaudeTokenizer(td TokenizerDiff) ClaudeTokenizerClass {
	c := ClaudeTokenizerClass{}
	allZero := true
	for probe, old := range claudeTokenizerVectors["old"] {
		v, ok := td.D[probe]
		if !ok {
			continue
		}
		c.Evaluated++
		allZero = allZero && v == 0
		if v == old {
			c.OldHits++
		}
		if v == claudeTokenizerVectors["new"][probe] {
			c.NewHits++
		}
	}
	switch {
	case c.Evaluated < claudeMinEvaluated:
		c.Reason = "too_few"
	case allZero:
		c.Reason = "all_zero"
	case c.OldHits == 0 && c.NewHits == 0:
		c.Reason = "not_claude"
	case float64(c.OldHits)/float64(c.Evaluated) >= claudeMinShare && c.NewHits <= 1:
		c.Tokenizer = "old"
	case float64(c.NewHits)/float64(c.Evaluated) >= claudeMinShare && c.OldHits <= 1:
		c.Tokenizer = "new"
	default:
		c.Reason = "mixed"
	}
	return c
}

// ---------------------------------------------------------------------------
// Gemini tokenizer generation
// ---------------------------------------------------------------------------

// geminiBase are the 13 base probes of the Gemini generation step; the
// five language probes carry a fixed +107 jump that looks like padding.
var (
	geminiBase = []ProbeID{"bedrock_probe", "cap_letter_count", "cap_needle_tiny", "cap_reverse_words", "cap_tower_of_hanoi",
		"identity_style_en", "identity_style_zh_tw", "ling_kr_num", "tok_count_num", "tok_edge_zwj", "tok_self_knowledge",
		"tok_split_word", "zh_creator_plain"}
	geminiLing = []ProbeID{"ling_de_chan", "ling_fr_pm", "ling_jp_pm", "ling_ru_pres", "ling_uk_pm"}
)

var geminiG4 = map[ProbeID]int{
	"bedrock_probe": 14, "cap_letter_count": -25, "cap_needle_tiny": 4, "cap_reverse_words": -19, "cap_tower_of_hanoi": 0,
	"identity_style_en": -10, "identity_style_zh_tw": -20, "ling_kr_num": -26, "tok_count_num": -15, "tok_edge_zwj": -22,
	"tok_self_knowledge": -13, "tok_split_word": -11, "zh_creator_plain": -2,
}

// geminiBaseVectors are the Gemini 4 and Gemini 3.x vectors.
var geminiBaseVectors = map[string]map[ProbeID]int{
	"g4": geminiG4,
	"g3": withOverrides(geminiG4, map[ProbeID]int{"bedrock_probe": -4, "cap_needle_tiny": 6, "ling_kr_num": -25,
		"tok_edge_zwj": -19, "tok_self_knowledge": -30, "zh_creator_plain": -17}),
}

var (
	geminiLingNoJump = map[ProbeID]int{"ling_de_chan": -30, "ling_fr_pm": -28, "ling_jp_pm": -27, "ling_ru_pres": -34, "ling_uk_pm": -27}
	geminiLingJump   = map[ProbeID]int{"ling_de_chan": 77, "ling_fr_pm": 79, "ling_jp_pm": 80, "ling_ru_pres": 73, "ling_uk_pm": 80}
)

// otherFamilyVectors are the official reference values of the base probes
// of the non-Gemini families (bedrock_probe not measured for them). The
// openai vector is exactly the tiktoken o200k count (see the local-count
// guard).
var otherFamilyVectors = map[string]map[ProbeID]int{
	"anthropic": {"cap_letter_count": -43, "cap_needle_tiny": 15, "cap_reverse_words": -27, "cap_tower_of_hanoi": -3, "identity_style_en": -27, "identity_style_zh_tw": -28, "ling_kr_num": -38, "tok_count_num": -38, "tok_edge_zwj": -29, "tok_self_knowledge": -47, "tok_split_word": -19, "zh_creator_plain": -29},
	"openai":    {"cap_letter_count": -26, "cap_needle_tiny": 3, "cap_reverse_words": -20, "cap_tower_of_hanoi": -1, "identity_style_en": -13, "identity_style_zh_tw": -11, "ling_kr_num": -25, "tok_count_num": -22, "tok_edge_zwj": -17, "tok_self_knowledge": -31, "tok_split_word": -12, "zh_creator_plain": -18},
	"deepseek":  {"cap_letter_count": -25, "cap_needle_tiny": 5, "cap_reverse_words": -19, "cap_tower_of_hanoi": 0, "identity_style_en": -12, "identity_style_zh_tw": -20, "ling_kr_num": -23, "tok_count_num": -20, "tok_edge_zwj": -15, "tok_self_knowledge": -29, "tok_split_word": -10, "zh_creator_plain": -23},
	"glm":       {"cap_letter_count": -29, "cap_needle_tiny": 0, "cap_reverse_words": -23, "cap_tower_of_hanoi": -3, "identity_style_en": -16, "identity_style_zh_tw": -18, "ling_kr_num": -25, "tok_count_num": -23, "tok_edge_zwj": -23, "tok_self_knowledge": -34, "tok_split_word": -15, "zh_creator_plain": -25},
	"qwen":      {"cap_letter_count": -27, "cap_needle_tiny": 4, "cap_reverse_words": -21, "cap_tower_of_hanoi": -1, "identity_style_en": -12, "identity_style_zh_tw": -23, "ling_kr_num": -29, "tok_count_num": -17, "tok_edge_zwj": -12, "tok_self_knowledge": -32, "tok_split_word": -13, "zh_creator_plain": -27},
}

// otherFamilies is the engine's order of the other families.
var otherFamilies = []string{"anthropic", "openai", "deepseek", "glm", "qwen"}

func withOverrides(base, overrides map[ProbeID]int) map[ProbeID]int {
	out := make(map[ProbeID]int, len(base))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overrides {
		out[k] = v
	}
	return out
}

const (
	geminiMinCluster = 3
	geminiMinHits    = 8
	geminiMinLead    = 3
	geminiMinShare   = 0.6
)

// GeminiTokenizerClass is which tokenizer class the differences match:
// g4, g3 or another family; Sub reads the Gemini 4 language probes.
type GeminiTokenizerClass struct {
	Class     string `json:"cls"` // g4 | g3 | anthropic | openai | deepseek | glm | qwen | ""
	Sub       string `json:"sub"` // argon | argon_carbon | carbon_neon_hydrogen | ""
	Hits      int    `json:"hits"`
	Evaluated int    `json:"evaluated"`
	Reason    string `json:"reason"` // too_few | no_match | ""
}

type geminiScore struct {
	hits, main, n int
	offset        int
	hasOffset     bool
}

// scoreGemini scores the probes whose deviation from ref falls into a
// cluster of at least three equal deviations; main is the largest cluster
// and offset its deviation (the smaller one on a tie).
func scoreGemini(d, ref map[ProbeID]int) geminiScore {
	counts := map[int]int{}
	s := geminiScore{}
	// Map order does not matter for the counts; the offset tie-break below
	// follows the engine (larger cluster, then smaller |deviation|).
	for p, v := range ref {
		x, ok := d[p]
		if !ok {
			continue
		}
		s.n++
		counts[x-v]++
	}
	deviations := make([]int, 0, len(counts))
	for dev := range counts {
		deviations = append(deviations, dev)
	}
	slices.Sort(deviations)
	best := 0
	for _, dev := range deviations {
		c := counts[dev]
		if c < geminiMinCluster {
			continue
		}
		s.hits += c
		if c > best || c == best && s.hasOffset && abs(dev) < abs(s.offset) {
			best, s.offset, s.hasOffset = c, dev, true
		}
	}
	s.main = best
	return s
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// ClassifyGeminiTokenizer reads the Gemini generation (or another family)
// of the differences: the class with the most clustered hits wins with at
// least 8 hits, at least 60 % of its probes, and a lead of 3 on the total or
// of 3 on the largest cluster (with a lead of at least 1 on the total).
func ClassifyGeminiTokenizer(td TokenizerDiff) GeminiTokenizerClass {
	evaluated := 0
	for _, p := range geminiBase {
		if _, ok := td.D[p]; ok {
			evaluated++
		}
	}
	if evaluated < geminiMinHits {
		return GeminiTokenizerClass{Reason: "too_few", Evaluated: evaluated}
	}
	type scored struct {
		class string
		score geminiScore
	}
	all := []scored{{"g4", scoreGemini(td.D, geminiBaseVectors["g4"])}, {"g3", scoreGemini(td.D, geminiBaseVectors["g3"])}}
	for _, f := range otherFamilies {
		all = append(all, scored{f, scoreGemini(td.D, otherFamilyVectors[f])})
	}
	slices.SortStableFunc(all, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score.hits, a.score.hits), cmp.Compare(b.score.main, a.score.main))
	})
	top := all[0]
	otherHits, otherMain := math.MinInt, math.MinInt
	for _, s := range all[1:] {
		otherHits, otherMain = max(otherHits, s.score.hits), max(otherMain, s.score.main)
	}
	leadTotal, leadMain := top.score.hits-otherHits, top.score.main-otherMain
	if !(top.score.hits >= geminiMinHits && float64(top.score.hits) >= geminiMinShare*float64(top.score.n) &&
		(leadTotal >= geminiMinLead || leadTotal >= 1 && leadMain >= geminiMinLead)) {
		return GeminiTokenizerClass{Reason: "no_match", Hits: top.score.hits, Evaluated: evaluated}
	}
	c := GeminiTokenizerClass{Class: top.class, Hits: top.score.hits, Evaluated: evaluated}
	if top.class == "g4" && top.score.hasOffset {
		var noJump []ProbeID
		read := 0
		for _, p := range geminiLing {
			x, ok := td.D[p]
			if !ok {
				break
			}
			rel := x - top.score.offset
			if rel == geminiLingJump[p] {
				read++
			} else if rel == geminiLingNoJump[p] {
				read++
				noJump = append(noJump, p)
			} else {
				break
			}
		}
		if read == len(geminiLing) {
			switch {
			case len(noJump) == len(geminiLing):
				c.Sub = "argon"
			case len(noJump) == 0:
				c.Sub = "carbon_neon_hydrogen"
			case len(noJump) == 1 && noJump[0] == "ling_de_chan":
				c.Sub = "argon_carbon"
			}
		}
	}
	return c
}
