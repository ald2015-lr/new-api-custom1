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
src/identity-signals/gemini-identity.ts, Copyright (C) 2026 BazaarLink,
licensed under the GNU Affero General Public License version 3 (declared
AGPL-3.0-only). Ported to Go and modified by new-api contributors on
2026-12-11. Because of these portions, this file may be used only under
version 3 of the License, not a later one.
*/
package quickcheck

import (
	"regexp"
	"slices"
	"strings"
)

// GeminiClaim is a Gemini 4 sub-model or a Gemini 3.x Flash or Pro claim.
type GeminiClaim struct {
	Gen string `json:"gen"` // g4 | g3
	Sub string `json:"sub"` // argon | carbon | neon | hydrogen | ""
}

var (
	geminiG4Claim = regexp.MustCompile(`gemini[-_ ]?4[-_ ]?(argon|carbon|neon|hydrogen)`)
	geminiG3Claim = regexp.MustCompile(`gemini[-_ ]?3(?:\.\d+)?[-_ ]?(?:flash|pro)`)
	// geminiExactClaim is a whole Gemini id the engine measured (written as
	// RealModelOf normalizes it): a 3.x Flash or Pro, optionally -preview, or
	// a Gemini 4 sub-model; a decorated id ("-vip") is not exact.
	geminiExactClaim = regexp.MustCompile(`^gemini-3(?:\.\d+)?-(?:flash|pro)(?:-preview)?$|^gemini-4-(?:argon|carbon|neon|hydrogen)$`)
)

// geminiClaimOf parses a claim; decorations such as "[tag]" or "-suffix"
// are ignored. nil for anything else (Gemini 2.5 was never measured).
func geminiClaimOf(model string) *GeminiClaim {
	m := strings.ToLower(model)
	if g4 := geminiG4Claim.FindStringSubmatch(m); g4 != nil {
		return &GeminiClaim{Gen: "g4", Sub: g4[1]}
	}
	if geminiG3Claim.MatchString(m) {
		return &GeminiClaim{Gen: "g3"}
	}
	return nil
}

// Gemini active signals: "Reply with the single word OK." is 38–41 prompt
// tokens on every Gemini 4 model and 7–8 on every 3.x model (a relay only
// adds tokens, so ≤ 12 is 3.x-sized), and max_tokens 65537 is accepted by
// every Gemini 4 model while most 3.x models reject it. Each only speaks
// against a Gemini 4 claim.
const (
	geminiShortG3Max       = 12
	geminiCapProbeMaxToken = 65_537
)

// GeminiActive is the reading of the two Gemini requests.
type GeminiActive struct {
	Status      string   `json:"status"` // ok | refused | endpoint_error
	ShortTokens *int     `json:"short_tokens"`
	Cap         string   `json:"cap"` // accepted | rejected | ""
	NotG4       []string `json:"not_g4"`
}

// decideGeminiActive reads the short and cap calls (cap nil when not sent).
func decideGeminiActive(short, capCall *Call) GeminiActive {
	if isRefusal(short) || isRefusal(capCall) {
		return GeminiActive{Status: "refused", NotG4: []string{}}
	}
	shortOK := short != nil && short.OK && short.Status != 0 && short.Status < 300
	if !shortOK && (short == nil || short.Status == 0) {
		return GeminiActive{Status: "endpoint_error", NotG4: []string{}}
	}
	a := GeminiActive{Status: "ok", NotG4: []string{}}
	if shortOK {
		a.ShortTokens = short.PromptTokens
	}
	if capCall != nil && capCall.Status != 0 {
		if capCall.Status >= 200 && capCall.Status < 300 && capCall.OK {
			a.Cap = "accepted"
		} else if capCall.Status == 400 || capCall.Status == 422 {
			a.Cap = "rejected"
		}
	}
	if a.ShortTokens != nil && *a.ShortTokens > 0 && *a.ShortTokens <= geminiShortG3Max {
		a.NotG4 = append(a.NotG4, "short_tokens")
	}
	if a.Cap == "rejected" {
		a.NotG4 = append(a.NotG4, "output_cap")
	}
	return a
}

// GeminiJudgement is what the Gemini readings say about a Gemini claim.
type GeminiJudgement struct {
	Outcome        string `json:"outcome"` // consistent | other_generation | other_family | other_submodel | no_info
	ObservedFamily string `json:"observed_family"`
	ObservedModel  string `json:"observed_model"`
	Source         string `json:"source"` // tokenizer | active | ""
}

// judgeGemini is the engine's judgement of a Gemini claim; nil when the
// claim is not a Gemini 4 or 3.x model. The tokenizer reading decides
// first; the active signals only add other_generation for a Gemini 4 claim
// when the tokenizer said nothing.
func judgeGemini(claim *GeminiClaim, c GeminiTokenizerClass, active *GeminiActive) *GeminiJudgement {
	if claim == nil {
		return nil
	}
	if c.Class != "" {
		if c.Class != "g4" && c.Class != "g3" {
			return &GeminiJudgement{Outcome: "other_family", ObservedFamily: c.Class, Source: "tokenizer"}
		}
		named := ""
		if c.Sub == "argon" {
			named = "Gemini 4 Argon"
		}
		if c.Class != claim.Gen {
			return &GeminiJudgement{Outcome: "other_generation", ObservedFamily: "google", ObservedModel: named, Source: "tokenizer"}
		}
		if claim.Gen == "g4" && c.Sub != "" && claim.Sub != "" && !slices.Contains(strings.Split(c.Sub, "_"), claim.Sub) {
			return &GeminiJudgement{Outcome: "other_submodel", ObservedFamily: "google", ObservedModel: named, Source: "tokenizer"}
		}
		return &GeminiJudgement{Outcome: "consistent", ObservedFamily: "google", Source: "tokenizer"}
	}
	if claim.Gen == "g4" && active != nil && active.Status == "ok" && len(active.NotG4) > 0 {
		return &GeminiJudgement{Outcome: "other_generation", Source: "active"}
	}
	return &GeminiJudgement{Outcome: "no_info"}
}
