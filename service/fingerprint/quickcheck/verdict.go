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
src/identity-signals/run.ts and identity-rules.ts (the rule semantics this
file encodes), Copyright (C) 2026 BazaarLink, licensed under the GNU Affero
General Public License version 3 (declared AGPL-3.0-only). Ported to Go and
modified by new-api contributors on 2026-12-11. Because of these portions,
this file may be used only under version 3 of the License, not a later one.
*/
package quickcheck

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/tokenkit"
)

// The combination of the readings into one verdict, with the guards a
// key-less check through a relay needs: locally counted usage imitates a
// tokenizer, an OpenAI-like count is never proof against a non-GPT claim,
// and only claims the engine measured get an accusing verdict.

// Set is a probe set; Path where the requests go.
type (
	Set  string
	Path string
)

const (
	SetLite     Set  = "lite"
	SetStandard Set  = "standard"
	PathSite    Path = "site"
	PathChannel Path = "channel"
)

// Verdicts, strengths and families.
const (
	VerdictNamedOther      = "named_other"
	VerdictOtherFamily     = "other_family"
	VerdictOtherGeneration = "other_generation"
	VerdictOtherSubmodel   = "other_submodel"
	VerdictConsistent      = "consistent"
	VerdictNoReading       = "no_reading"

	StrengthStrong = "strong"
	StrengthWeak   = "weak"
	StrengthNone   = "none"

	FamilyGoogle    = "google"
	FamilyAnthropic = "anthropic"
	FamilyOpenAI    = "openai"
)

// Detected-model codes (the console translates them).
const (
	DetectedGemini3x       = "gemini_3x"
	DetectedGemini4        = "gemini_4"
	DetectedGemini4Argon   = "gemini_4_argon"
	DetectedClaudeOldToken = "claude_old_tokenizer"
	DetectedClaudeNewToken = "claude_new_tokenizer"
)

// Claim is what a site name says it serves: its real model (RealModelOf)
// and what the engine's tables know of it.
type Claim struct {
	Model  string       `json:"model"`
	Family string       `json:"family"`
	Gemini *GeminiClaim `json:"-"`
	// Claude is the canonical Claude id ("" when not a Claude id).
	Claude string `json:"-"`
	// GPT: a gpt-5* or gpt-6* claim (the GPT identity probe).
	GPT bool `json:"-"`
}

// NewClaim reads a real model name.
func NewClaim(model string) Claim {
	c := Claim{Model: model, Gemini: geminiClaimOf(model), Claude: canonicalClaudeID(model), GPT: gptEligible(model)}
	lower := strings.ToLower(model)
	switch {
	case strings.HasPrefix(lower, "gemini"):
		c.Family = FamilyGoogle
	case strings.HasPrefix(lower, "claude"):
		c.Family = FamilyAnthropic
	case slices.ContainsFunc([]string{"gpt-", "chatgpt", "o1", "o3", "o4"}, func(p string) bool { return strings.HasPrefix(lower, p) }):
		c.Family = FamilyOpenAI
	case strings.HasPrefix(lower, "deepseek"):
		c.Family = "deepseek"
	case strings.HasPrefix(lower, "glm"):
		c.Family = "glm"
	case strings.HasPrefix(lower, "qwen"):
		c.Family = "qwen"
	}
	return c
}

// Generation is the claim's measured generation: g3 or g4 for Gemini, old
// or new tokenizer for a measured Claude id.
func (c Claim) Generation() string {
	switch {
	case c.Gemini != nil:
		return c.Gemini.Gen
	case c.claudeMeasured():
		return claudeTokenizerOf(c.Claude)
	}
	return ""
}

func (c Claim) claudeMeasured() bool {
	return c.Claude != "" && (slices.Contains(claudeTokenizerModels["old"], c.Claude) || slices.Contains(claudeTokenizerModels["new"], c.Claude))
}

// covered: the engine's tables were measured on the claim (Gemini 3.x and
// 4, canonical Claude ids, GPT 5/6). familyCovered: a family-level claim
// of a measured other family (consistent and other_family only).
func (c Claim) covered() bool { return c.Gemini != nil || c.claudeMeasured() || c.GPT }

func (c Claim) familyCovered() bool {
	return c.covered() || c.familyLevel()
}

// familyLevel: deepseek, glm and qwen claims are read at the family level
// only (the tokenizer tells the family, never the model).
func (c Claim) familyLevel() bool {
	return c.Family == "deepseek" || c.Family == "glm" || c.Family == "qwen"
}

// Supported reports whether a check of the claim can read anything: a
// measured Gemini, Claude or GPT claim, or a deepseek, glm or qwen family
// claim. Any other claim only ever reads no_reading.
func (c Claim) Supported() bool { return c.familyCovered() }

// Exact reports whether the claim names exactly one model the engine knows
// (or a family-level deepseek, glm or qwen claim): an openaiTable id, a
// measured Claude id written as its canonical id, or a whole Gemini id. Only
// an exact claim's finding may accuse publicly; a decorated name such as
// gpt-5.5-vip may be a marketing suffix or a real variant, which the engine
// cannot tell apart.
func (c Claim) Exact() bool {
	switch {
	case c.familyLevel():
		return true
	case c.Family == FamilyOpenAI:
		_, ok := openaiTable[normalizeClaimedModel(c.Model)]
		return ok
	case c.Family == FamilyAnthropic:
		canonical, _ := strings.CutPrefix(c.Claude, "anthropic/")
		return c.claudeMeasured() && normalizeClaimedModel(c.Model) == strings.ReplaceAll(canonical, ".", "-")
	case c.Family == FamilyGoogle:
		return c.Gemini != nil && geminiExactClaim.MatchString(strings.ToLower(strings.TrimSpace(c.Model)))
	}
	return false
}

// Identity is the model the claim names as far as the id parser can tell:
// the canonical Claude id (claude-opus-4-7-vip and claude-opus-4-7 share
// one), the family of a deepseek, glm or qwen claim, else the normalized id
// (so gpt-5.5-vip and gpt-5.5 differ).
func (c Claim) Identity() string {
	switch {
	case c.Claude != "":
		return c.Claude
	case c.familyLevel():
		return c.Family
	}
	return normalizeClaimedModel(c.Model)
}

// readsTokenizer: GPT claims on the lite set read the GPT probe only.
func readsTokenizer(claim Claim, set Set) bool {
	return !(claim.GPT && set == SetLite)
}

// TokenizerPlan is the tokenizer requests of the set: symbol_exact first.
func TokenizerPlan(claim Claim, set Set) []ProbeID {
	if !readsTokenizer(claim, set) {
		return nil
	}
	ids := []ProbeID{ProbeSymbolExact}
	if set == SetLite {
		return append(ids, liteTokenizerProbes...)
	}
	return append(ids, TokenizerDiffProbes...)
}

// activePlan is the most active requests a check of claim can send.
func activePlan(claim Claim, set Set, path Path) []ProbeID {
	switch {
	case claim.Gemini != nil && claim.Gemini.Gen == "g4":
		return []ProbeID{ProbeGeminiShort, ProbeGeminiCap}
	case claim.Claude != "" && set == SetStandard:
		ids := []ProbeID{ProbeClaudeBetweenTools, ProbeClaudeForcedTool, ProbeClaudeTemperature}
		if path != PathChannel {
			ids = append(ids, ProbeClaudeComputerTool, ProbeClaudeSpeedFast)
		}
		return append(ids, ProbeClaudeOutputCap, ProbeClaudeThinking)
	case claim.GPT:
		return []ProbeID{ProbeGPTBogus, ProbeGPTNone, ProbeGPTMax, ProbeGPTTrivHigh, ProbeGPTTrivMedium, ProbeGPTPrimeLow1, ProbeGPTPrimeLow2}
	}
	return nil
}

// Plan is every request a check of claim with set on path may send, in
// order; the first is symbol_exact when the set reads the tokenizer. Its
// length is the check's maximum request count.
func Plan(claim Claim, set Set, path Path) []ProbeID {
	return append(TokenizerPlan(claim, set), activePlan(claim, set, path)...)
}

// sendFunc sends one probe with a timeout; stopped means the host stopped
// the check (cancel, budget) and nothing more may be sent.
type sendFunc func(ctx context.Context, id ProbeID, timeout time.Duration) (call *Call, stopped bool)

// Send sends one probe; a nil Call is a request that got no usable answer.
// stopped tells the collectors to send nothing more.
type Send func(ctx context.Context, p Probe) (call *Call, stopped bool)

// Active is the reading of the active probes.
type Active struct {
	Gemini    *GeminiActive     `json:"gemini_active"`
	Behavior  *ClaudeBehavior   `json:"claude_behavior"`
	OutputCap *ClaudeOutputCap  `json:"claude_output_cap"`
	Signature *SignatureSummary `json:"claude_signature"`
	OpenAI    *OpenAIIdentity   `json:"openai"`
	// Refused: a refusal stopped the active probes; Stopped: the host did.
	Refused bool `json:"-"`
	Stopped bool `json:"-"`
}

// CollectActive sends the active probes of claim one at a time in the
// engine's order (never retried; a refusal stops them all) and reads them.
func CollectActive(ctx context.Context, claim Claim, set Set, path Path, send Send) Active {
	a := Active{}
	stopped := false
	wrapped := func(ctx context.Context, id ProbeID, timeout time.Duration) (*Call, bool) {
		if stopped || ctx.Err() != nil {
			stopped = true
			return nil, true
		}
		p := ProbeOf(id)
		p.Timeout = min(p.Timeout, timeout)
		call, stop := send(ctx, p)
		if stop {
			stopped = true
		}
		return call, stop
	}
	plan := activePlan(claim, set, path)
	switch {
	case len(plan) == 0:
	case claim.Gemini != nil:
		short, stop := wrapped(ctx, ProbeGeminiShort, 30*time.Second)
		if stop {
			break
		}
		if isRefusal(short) || short == nil || short.Status == 0 {
			g := decideGeminiActive(short, nil)
			a.Gemini = &g
			break
		}
		capCall, stop := wrapped(ctx, ProbeGeminiCap, 30*time.Second)
		if stop {
			capCall = nil
		}
		g := decideGeminiActive(short, capCall)
		a.Gemini = &g
	case claim.Claude != "":
		b := collectClaudeBehavior(ctx, wrapped, path, time.Now)
		a.Behavior = &b
		if b.Status != "ok" || stopped {
			break
		}
		capCall, stop := wrapped(ctx, ProbeClaudeOutputCap, claudeBehaviorCallTimeout)
		if stop {
			break
		}
		out := classifyOutputCap(capCall)
		a.OutputCap = &out
		if out.Kind == "refused" {
			break
		}
		think, stop := wrapped(ctx, ProbeClaudeThinking, 30*time.Second)
		if stop || think == nil || isRefusal(think) || !think.OK {
			break
		}
		a.Signature = summarizeSignatures(think.Signatures)
	case claim.GPT:
		o := collectOpenai(ctx, claim.Model, wrapped, time.Now)
		a.OpenAI = &o
	}
	a.Stopped = stopped
	a.Refused = a.Gemini != nil && a.Gemini.Status == "refused" || a.Behavior != nil && a.Behavior.Status == "refused" ||
		a.OutputCap != nil && a.OutputCap.Kind == "refused" || a.OpenAI != nil && a.OpenAI.Status == "refused"
	return a
}

// ---------------------------------------------------------------------------
// Local-count guard
// ---------------------------------------------------------------------------

// Local-count labels: the difference vector a relay or new-api itself would
// produce by counting the prompt locally.
const (
	LocalCountO200k    = "o200k"
	LocalCountCl100k   = "cl100k"
	LocalCountEstimate = "gateway_estimate"
)

// localVectorMinHits is how many probes must equal a local vector.
const localVectorMinHits = 8

type localVector struct {
	label string
	d     map[ProbeID]int
}

func countVector(count func(text string) int) map[ProbeID]int {
	ref := count(tokenizerProbes[0].Prompt)
	d := make(map[ProbeID]int, len(tokenizerProbes)-1)
	for _, p := range tokenizerProbes[1:] {
		d[p.ID] = count(p.Prompt) - ref
	}
	return d
}

// o200k and cl100k are constants of the probe texts, computed once.
var (
	o200kVector  = sync.OnceValue(func() map[ProbeID]int { return countVector(func(s string) int { return tokenkit.Count("gpt-4o", s) }) })
	cl100kVector = sync.OnceValue(func() map[ProbeID]int { return countVector(func(s string) int { return tokenkit.Count("gpt-4", s) }) })
)

// LocalVectors are the difference vectors of local counting for a site
// name and its real model: tiktoken o200k and cl100k, and new-api's own
// count and estimate of the two names.
func LocalVectors(publicName, realModel string) []localVector {
	vectors := []localVector{{LocalCountO200k, o200kVector()}, {LocalCountCl100k, cl100kVector()}}
	for _, name := range []string{publicName, realModel} {
		if name == "" {
			continue
		}
		vectors = append(vectors,
			localVector{LocalCountEstimate, countVector(func(s string) int { return tokenkit.Count(name, s) })},
			localVector{LocalCountEstimate, countVector(func(s string) int { return tokenkit.Estimate(name, s) })})
	}
	// Deduplicate equal vectors, keeping the first label.
	out := vectors[:0]
	for _, v := range vectors {
		if !slices.ContainsFunc(out, func(o localVector) bool { return mapsEqual(o.d, v.d) }) {
			out = append(out, v)
		}
	}
	return out
}

func mapsEqual(a, b map[ProbeID]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// localCountOf is the label of the local vector the differences equal on
// at least 8 probes, "" when none.
func localCountOf(td TokenizerDiff, vectors []localVector) string {
	for _, v := range vectors {
		hits := 0
		for p, x := range td.D {
			if want, ok := v.d[p]; ok && want == x {
				hits++
			}
		}
		if hits >= localVectorMinHits {
			return v.label
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Reading
// ---------------------------------------------------------------------------

// TokenizerView is the stored tokenizer reading.
type TokenizerView struct {
	RefTokens  int                  `json:"ref_tokens"`
	Inflated   bool                 `json:"inflated"`
	N          int                  `json:"n"`
	D          map[ProbeID]int      `json:"d"`
	Claude     ClaudeTokenizerClass `json:"claude"`
	Gemini     GeminiTokenizerClass `json:"gemini"`
	LocalCount string               `json:"local_count"`
}

// ClaimView is the stored claim.
type ClaimView struct {
	Family     string `json:"family"`
	Generation string `json:"generation"`
	Model      string `json:"model"`
}

// RequestCounts are the requests of a check.
type RequestCounts struct {
	Planned  int `json:"planned"`
	Sent     int `json:"sent"`
	Answered int `json:"answered"`
}

// Signals is what a quick check stores: codes, counts and model ids only.
type Signals struct {
	Engine    string         `json:"engine"`
	Set       Set            `json:"set"`
	Path      Path           `json:"path"`
	Claim     ClaimView      `json:"claim"`
	Tokenizer *TokenizerView `json:"tokenizer"`
	Active
	Requests RequestCounts `json:"requests"`
}

// Result is the verdict of a check and its signals.
type Result struct {
	Verdict        string   `json:"verdict"`
	DetectedFamily string   `json:"detected_family"`
	DetectedModel  string   `json:"detected_model"`
	Decisive       []string `json:"decisive"`
	Abstain        []string `json:"abstain"`
	Signals        Signals  `json:"signals"`
	// gptNamed and geminiFamily mark the readings that may become strong.
	gptNamed     bool
	geminiFamily bool
}

// Tokenizer input of Read: the prompt tokens of the tokenizer probes that
// answered with usage, and whether any of them was estimated by the
// gateway, zeroed by the relay, or missing.
type TokenizerInput struct {
	Prompt    map[ProbeID]int
	Estimated bool
	Zeroed    bool
	// RefAnswered: symbol_exact answered 2xx (with or without usage).
	RefAnswered bool
}

// Read combines the readings of one check into its verdict (first that
// applies: named_other, other_family, other_generation, other_submodel,
// consistent, no_reading) after the guards.
func Read(claim Claim, set Set, path Path, publicName string, tok *TokenizerInput, active Active, requests RequestCounts) Result {
	r := Result{Decisive: []string{}, Abstain: []string{}}
	abstain := func(code string) {
		if !slices.Contains(r.Abstain, code) {
			r.Abstain = append(r.Abstain, code)
		}
	}
	r.Signals = Signals{Engine: EngineVersion, Set: set, Path: path, Active: active, Requests: requests,
		Claim: ClaimView{Family: claim.Family, Generation: claim.Generation(), Model: claim.Model}}

	// The tokenizer reading, after the guards.
	tokFamily, tokGen, tokSub := "", "", ""
	if tok != nil {
		td := AnalyzeTokenizerDiff(tok.Prompt)
		view := &TokenizerView{RefTokens: td.RefTokens, Inflated: td.Inflated, N: len(td.D), D: td.D,
			Claude: ClassifyClaudeTokenizer(td), Gemini: ClassifyGeminiTokenizer(td)}
		r.Signals.Tokenizer = view
		allZero := len(td.D) > 0
		for _, v := range td.D {
			allZero = allZero && v == 0
		}
		switch {
		case td.RefTokens == 0 && tok.Zeroed:
			abstain("usage_zeroed")
		case td.RefTokens == 0:
			abstain("no_usage")
		case allZero:
			abstain("all_zero")
		default:
			if tok.Estimated {
				view.LocalCount = LocalCountEstimate
			} else {
				view.LocalCount = localCountOf(td, LocalVectors(publicName, claim.Model))
			}
			if td.Inflated {
				abstain("inflated")
			}
			if view.LocalCount != "" {
				abstain("usage_counted_locally")
				break
			}
			switch {
			case view.Claude.Tokenizer != "":
				tokFamily, tokGen = FamilyAnthropic, view.Claude.Tokenizer
			case view.Gemini.Class == "g3" || view.Gemini.Class == "g4":
				tokFamily, tokGen, tokSub = FamilyGoogle, view.Gemini.Class, view.Gemini.Sub
			case view.Gemini.Class != "":
				tokFamily = view.Gemini.Class
			default:
				for _, reason := range []string{view.Gemini.Reason, view.Claude.Reason} {
					if reason != "" {
						abstain(reason)
					}
				}
			}
			if tokFamily == FamilyOpenAI && claim.Family != FamilyOpenAI {
				// Either a GPT model or a relay counting with tiktoken.
				abstain("openai_like_counting")
				tokFamily = ""
			}
		}
	}
	if path == PathSite && tokFamily != "" {
		abstain("mixed_channels")
	}
	tokDetected := detectedOf(tokFamily, tokGen, tokSub)

	// Active abstentions.
	if active.Stopped {
		abstain("cancelled")
	}
	if active.Gemini != nil && active.Gemini.Status != "ok" {
		abstain(active.Gemini.Status)
	}
	if b := active.Behavior; b != nil {
		switch {
		case b.Status != "ok":
			abstain(b.Status)
		case b.Conflict:
			abstain("conflict")
		case b.Sanitized:
			abstain("sanitized")
		case b.Stop == "budget":
			abstain("time_budget")
		}
		for _, code := range b.Codes {
			if code == "masked" {
				abstain("masked")
			}
		}
	}
	if c := active.OutputCap; c != nil && c.Kind == "masked" {
		abstain("masked")
	}
	if s := active.Signature; s != nil {
		if s.Unreadable > 0 {
			abstain("unreadable")
		}
		if s.Compact > 0 && len(s.Models) == 0 {
			abstain("compact")
		}
	}
	if o := active.OpenAI; o != nil {
		switch {
		case o.Status != "ok":
			abstain(o.Status)
		case o.Swallowed:
			abstain("swallowed")
		case o.Outcome == "no_info":
			abstain("no_info")
		}
		if o.RelayPrecheckObserved {
			abstain("relay_precheck")
		}
		if o.NamedConflict {
			abstain("conflict")
		}
	}

	set3 := func(verdict, family, model string, decisive ...string) Result {
		r.Verdict, r.DetectedFamily, r.DetectedModel = verdict, family, model
		r.Decisive = append(r.Decisive, decisive...)
		return r
	}

	// 1. named_other.
	if o := active.OpenAI; o != nil && o.Outcome == VerdictNamedOther && !o.NamedConflict && o.NamedModel != "" {
		r.gptNamed = true
		return set3(VerdictNamedOther, FamilyOpenAI, o.NamedModel, "openai_identity")
	}
	if claim.Claude != "" {
		if b := active.Behavior; b != nil && b.Status == "ok" && !b.Conflict && b.Strength == "named" && b.Decided != claim.Claude {
			return set3(VerdictNamedOther, FamilyAnthropic, b.Decided, "claude_behavior")
		}
		if s := active.Signature; s != nil && len(s.Models) == 1 && s.Models[0] != claim.Claude {
			return set3(VerdictNamedOther, FamilyAnthropic, s.Models[0], "claude_signature")
		}
		if c := active.OutputCap; c != nil && c.NamedModel != "" && c.NamedModel != claim.Claude {
			return set3(VerdictNamedOther, FamilyAnthropic, c.NamedModel, "claude_output_cap")
		}
	}

	// Claims outside the measured tables get no other_* verdict.
	if !claim.familyCovered() {
		abstain("claim_not_covered")
		r.Verdict, r.DetectedFamily, r.DetectedModel = VerdictNoReading, tokFamily, tokDetected
		return r
	}

	// 2. other_family.
	if tokFamily != "" && tokFamily != claim.Family {
		r.geminiFamily = claim.Gemini != nil && tokFamily != FamilyOpenAI
		return set3(VerdictOtherFamily, tokFamily, tokDetected, "tokenizer")
	}
	if claim.covered() {
		// 3. other_generation.
		if tokFamily == FamilyGoogle && claim.Gemini != nil && tokGen != claim.Gemini.Gen {
			return set3(VerdictOtherGeneration, FamilyGoogle, tokDetected, "tokenizer")
		}
		if tokFamily == FamilyAnthropic && claim.claudeMeasured() && tokGen != "" && tokGen != claudeTokenizerOf(claim.Claude) {
			return set3(VerdictOtherGeneration, FamilyAnthropic, tokDetected, "tokenizer")
		}
		if tokFamily == "" && claim.Gemini != nil && claim.Gemini.Gen == "g4" && active.Gemini != nil && active.Gemini.Status == "ok" && len(active.Gemini.NotG4) > 0 {
			return set3(VerdictOtherGeneration, "", "", "gemini_active")
		}
		if outputCapContradicts(active.OutputCap, claim.Claude) == 1 {
			return set3(VerdictOtherGeneration, FamilyAnthropic, "", "claude_output_cap")
		}
		// 4. other_submodel.
		if tokFamily == FamilyGoogle && claim.Gemini != nil && claim.Gemini.Gen == "g4" && tokGen == "g4" && tokSub != "" &&
			claim.Gemini.Sub != "" && !slices.Contains(strings.Split(tokSub, "_"), claim.Gemini.Sub) {
			return set3(VerdictOtherSubmodel, FamilyGoogle, tokDetected, "tokenizer")
		}
		if b := active.Behavior; b != nil && b.Status == "ok" && !b.Conflict && b.Strength == "pattern" && b.Decided != claim.Claude {
			return set3(VerdictOtherSubmodel, FamilyAnthropic, b.Decided, "claude_behavior")
		}
		if o := active.OpenAI; o != nil && o.Outcome == "contradiction" {
			return set3(VerdictOtherSubmodel, FamilyOpenAI, "", "openai_identity")
		}
	}

	// 5. consistent.
	var decisive []string
	if tokFamily != "" && tokFamily == claim.Family {
		decisive = append(decisive, "tokenizer")
	}
	if o := active.OpenAI; o != nil && o.Outcome == VerdictConsistent {
		decisive = append(decisive, "openai_identity")
	}
	if b := active.Behavior; b != nil && b.Status == "ok" && b.Decided != "" && b.Decided == claim.Claude {
		decisive = append(decisive, "claude_behavior")
	}
	if len(decisive) > 0 {
		family := claim.Family
		return set3(VerdictConsistent, family, tokDetected, decisive...)
	}

	// 6. no_reading.
	r.Verdict, r.DetectedFamily, r.DetectedModel = VerdictNoReading, tokFamily, tokDetected
	return r
}

// detectedOf is the detected-model code of a tokenizer reading.
func detectedOf(family, gen, sub string) string {
	switch {
	case family == FamilyGoogle && gen == "g3":
		return DetectedGemini3x
	case family == FamilyGoogle && gen == "g4" && sub == "argon":
		return DetectedGemini4Argon
	case family == FamilyGoogle && gen == "g4":
		return DetectedGemini4
	case family == FamilyAnthropic && gen == "old":
		return DetectedClaudeOldToken
	case family == FamilyAnthropic && gen == "new":
		return DetectedClaudeNewToken
	}
	return ""
}

// BaseStrength is the strength before the repeat rule: weak for any verdict
// but no_reading, none for no_reading.
func BaseStrength(r Result) string {
	if r.Verdict == VerdictNoReading || r.Verdict == "" {
		return StrengthNone
	}
	return StrengthWeak
}

// StrongCandidate reports whether r is one of the engine's backtested
// accusations, which become strong once seen again on an earlier UTC day
// within 7 days, and the key the earlier finding must repeat: (a) a GPT
// upstream naming another model (any path), the named model; (b) a Gemini
// claim's tokenizer reading of another family but openai, on the channel
// path, not inflated, without local counting, the family.
func StrongCandidate(r Result, path Path) (key string, ok bool) {
	if r.Verdict == VerdictNamedOther && r.gptNamed {
		return r.DetectedModel, true
	}
	if r.Verdict == VerdictOtherFamily && r.geminiFamily && path == PathChannel {
		if t := r.Signals.Tokenizer; t != nil && !t.Inflated && t.LocalCount == "" {
			return r.DetectedFamily, true
		}
	}
	return "", false
}
