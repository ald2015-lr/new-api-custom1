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
src/identity-signals/openai-identity.ts, openai-identity-table.ts and
openai-error-source.ts, Copyright (C) 2026 BazaarLink, licensed under the
GNU Affero General Public License version 3 (declared AGPL-3.0-only).
Ported to Go and modified by new-api contributors on 2026-12-11. Because of
these portions, this file may be used only under version 3 of the License,
not a later one.
*/
package quickcheck

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
)

// GPT identity: a relay that injects a hidden system prompt cannot change
// how the upstream validates a reasoning effort, nor how many reasoning
// tokens a model spends on a fixed question at a fixed effort. An upstream
// name different from the claim may accuse (a relay would never forge a
// self-incriminating name); a name equal to the claim never upgrades a
// verdict; nothing is evaluated on a relay that swallows the effort.

const (
	openaiCallTimeout  = 60 * time.Second
	openaiTotalTimeout = 90 * time.Second
	openaiMaxTokens    = 2000
	openaiZeroMax      = 2
	openaiPosMin       = 8
)

var gptClaimRe = regexp.MustCompile(`^gpt-[56]`)

// gptEligible: GPT 5 and 6 claims get the GPT identity probe.
func gptEligible(model string) bool {
	return gptClaimRe.MatchString(normalizeClaimedModel(model))
}

// ---------------------------------------------------------------------------
// Error source
// ---------------------------------------------------------------------------

var (
	upstreamNamedRe   = regexp.MustCompile(`(?i)is not supported with the '(gpt-[a-z0-9.-]+?-20\d\d-\d\d-\d\d)' model`)
	relayPrecheckRe   = regexp.MustCompile(`(?i)\bdoes not support reasoning effort\b`)
	invalidValueRe    = regexp.MustCompile(`(?i)\binvalid (?:value|option)\b|expected one of`)
	rejectedGenericRe = regexp.MustCompile(`(?i)reasoning is mandatory for this endpoint`)
	openaiMaskedRe    = regexp.MustCompile(`(?i)upstream request failed|^\s*provider returned error\s*$|^\s*request failed`)
	snapshotDateRe    = regexp.MustCompile(`-20\d\d-\d\d-\d\d$`)
)

// canonicalFromSnapshot: "gpt-5.4-2026-03-05" → "openai/gpt-5.4".
func canonicalFromSnapshot(snapshot string) string {
	return "openai/" + snapshotDateRe.ReplaceAllString(strings.ToLower(snapshot), "")
}

// openaiErrorSource classifies who produced a rejection; only the upstream's
// own sentence names the served model.
func openaiErrorSource(c *Call) (kind, model string) {
	texts := errorTexts(c)
	for _, t := range texts {
		if m := upstreamNamedRe.FindStringSubmatch(t); m != nil {
			return "upstream_named", canonicalFromSnapshot(m[1])
		}
	}
	all := strings.Join(texts, "\n")
	switch {
	case relayPrecheckRe.MatchString(all):
		return "relay_precheck", ""
	case rejectedGenericRe.MatchString(all):
		return "rejected_generic", ""
	case invalidValueRe.MatchString(all):
		return "invalid_value", ""
	case len(texts) > 0 && openaiMaskedRe.MatchString(texts[0]):
		return "masked", ""
	}
	return "rejected_other", ""
}

// ---------------------------------------------------------------------------
// Table
// ---------------------------------------------------------------------------

type openaiProfile struct{ trivMedium, trivHigh, trivMax, primeLow string } // zero | pos | ""

type openaiExpect struct {
	none, max string // accept | reject
	group     string
	profile   openaiProfile
}

var (
	openaiG1  = openaiProfile{"zero", "zero", "zero", "pos"}
	openaiG1L = openaiProfile{"zero", "zero", "", "zero"}
	openaiG2  = openaiProfile{"zero", "zero", "pos", ""}
	openaiG2B = openaiProfile{"zero", "zero", "pos", "zero"}
	openaiG3  = openaiProfile{"zero", "", "pos", "pos"}
	openaiG5  = openaiProfile{"pos", "pos", "pos", ""}
	openaiG4  = openaiProfile{"", "", "pos", "pos"}
)

// openaiTable is keyed by normalizeClaimedModel ids ("gpt-5-4-mini").
var openaiTable = map[string]openaiExpect{
	"gpt-5-2":       {"accept", "reject", "G4", openaiG4},
	"gpt-5-4":       {"accept", "reject", "G4", openaiG4},
	"gpt-5-4-mini":  {"accept", "reject", "G4", openaiG4},
	"gpt-5-5":       {"accept", "reject", "G4", openaiG4},
	"gpt-5-6-sol":   {"accept", "accept", "G1", openaiG1},
	"gpt-5-6-terra": {"accept", "accept", "G1", openaiG1},
	"gpt-6-1-terra": {"accept", "accept", "G1", openaiG1},
	"gpt-5-6-luna":  {"accept", "accept", "G1L", openaiG1L},
	"gpt-6-sol":     {"accept", "accept", "G2", openaiG2},
	"gpt-6-2-sol":   {"reject", "accept", "G2b", openaiG2B},
	"gpt-6-2-astra": {"reject", "accept", "G2b", openaiG2B},
	"gpt-6-astra":   {"reject", "accept", "G3", openaiG3},
	"gpt-6-1-sol":   {"reject", "accept", "G3", openaiG3},
	"gpt-6-luna":    {"accept", "accept", "G5", openaiG5},
}

var openaiTableKeys = func() []string {
	keys := make([]string, 0, len(openaiTable))
	for k := range openaiTable {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}()

var openaiKeyVersionRe = regexp.MustCompile(`^gpt-(\d+)-(\d+)(-|$)`)

// canonicalOfKey: table key "gpt-5-4-mini" → "openai/gpt-5.4-mini".
func canonicalOfKey(key string) string {
	return "openai/" + openaiKeyVersionRe.ReplaceAllString(key, "gpt-$1.$2$3")
}

// ---------------------------------------------------------------------------
// Observations and decision
// ---------------------------------------------------------------------------

type openaiObs struct {
	kind  string // accepted named relay_precheck invalid_value rejected unavailable refused error
	r     *int   // reasoning tokens of an accepted answer
	model string
}

// reasoningOf is the reported reasoning count, or 0 when the relay omits
// it and the whole completion is answer-sized (≤ 6).
func reasoningOf(c *Call) *int {
	if c.ReasoningTokens != nil {
		return c.ReasoningTokens
	}
	if c.CompletionTokens != nil && *c.CompletionTokens <= 6 {
		zero := 0
		return &zero
	}
	return nil
}

func classifyOpenai(c *Call) openaiObs {
	switch {
	case c == nil || c.GatewayError:
		return openaiObs{kind: "error"}
	case isRefusal(c):
		return openaiObs{kind: "refused"}
	case c.Status >= 200 && c.Status < 300:
		if c.OK {
			return openaiObs{kind: "accepted", r: reasoningOf(c)}
		}
		return openaiObs{kind: "error"}
	case c.Status == 404:
		return openaiObs{kind: "unavailable"}
	case c.Status == 400 || c.Status == 422:
		switch kind, model := openaiErrorSource(c); kind {
		case "upstream_named":
			return openaiObs{kind: "named", model: model}
		case "relay_precheck", "invalid_value":
			return openaiObs{kind: kind}
		}
		return openaiObs{kind: "rejected"}
	}
	return openaiObs{kind: "error"}
}

func (o openaiObs) code() string {
	switch o.kind {
	case "accepted":
		if o.r == nil {
			return "accepted:r=?"
		}
		return "accepted:r=" + itoa(*o.r)
	case "named":
		return "named:" + o.model
	}
	return o.kind
}

// OpenAIIdentity is the reading of the GPT identity probe.
type OpenAIIdentity struct {
	Status                string             `json:"status"` // ok | refused | endpoint_error
	Codes                 map[ProbeID]string `json:"codes"`
	Swallowed             bool               `json:"swallowed"`
	NamedModel            string             `json:"named_model"`
	NamedConflict         bool               `json:"named_conflict"`
	NamedOther            bool               `json:"named_other"`
	EffortContradiction   []string           `json:"effort_contradiction"`
	ProfileContradiction  []string           `json:"profile_contradiction"`
	Candidates            []string           `json:"candidates"`
	Outcome               string             `json:"outcome"` // named_other contradiction consistent swallowed no_info
	Calls                 int                `json:"calls"`
	RelayPrecheckObserved bool               `json:"relay_precheck"`
}

type openaiFeatures struct {
	trivMedium, trivHigh, trivMax *int
	primeLow                      []int
}

func openaiFeaturesOf(obs map[ProbeID]openaiObs) openaiFeatures {
	r := func(p ProbeID) *int {
		if o, ok := obs[p]; ok && o.kind == "accepted" {
			return o.r
		}
		return nil
	}
	f := openaiFeatures{trivMedium: r(ProbeGPTTrivMedium), trivHigh: r(ProbeGPTTrivHigh), trivMax: r(ProbeGPTMax)}
	for _, p := range []ProbeID{ProbeGPTPrimeLow1, ProbeGPTPrimeLow2} {
		if v := r(p); v != nil {
			f.primeLow = append(f.primeLow, *v)
		}
	}
	return f
}

// openaiContradicts: single samples for the trivial question; primeLow
// needs both samples to agree.
func openaiContradicts(exp, feature string, f openaiFeatures) bool {
	if exp == "" {
		return false
	}
	if feature == "primeLow" {
		if len(f.primeLow) < 2 {
			return false
		}
		for _, x := range f.primeLow {
			if exp == "zero" && x < openaiPosMin || exp == "pos" && x > openaiZeroMax {
				return false
			}
		}
		return true
	}
	var x *int
	switch feature {
	case "trivMedium":
		x = f.trivMedium
	case "trivHigh":
		x = f.trivHigh
	case "trivMax":
		x = f.trivMax
	}
	if x == nil {
		return false
	}
	if exp == "zero" {
		return *x >= openaiPosMin
	}
	return *x <= openaiZeroMax
}

func openaiProfileContradictions(exp openaiExpect, f openaiFeatures) []string {
	out := []string{}
	for _, item := range []struct{ feature, exp string }{
		{"trivMedium", exp.profile.trivMedium}, {"trivHigh", exp.profile.trivHigh},
		{"trivMax", exp.profile.trivMax}, {"primeLow", exp.profile.primeLow},
	} {
		if openaiContradicts(item.exp, item.feature, f) {
			out = append(out, item.feature)
		}
	}
	return out
}

func openaiEffortContradictions(exp openaiExpect, obs map[ProbeID]openaiObs, claimedKey string) []string {
	out := []string{}
	for _, e := range []struct {
		probe  ProbeID
		name   string
		expect string
	}{{ProbeGPTNone, "none", exp.none}, {ProbeGPTMax, "max", exp.max}} {
		o, ok := obs[e.probe]
		if !ok || o.kind != "rejected" && o.kind != "named" {
			continue
		}
		if o.kind == "named" && normalizeClaimedModel(o.model) != claimedKey {
			continue
		}
		if e.expect == "accept" {
			out = append(out, e.name)
		}
	}
	return out
}

// decideOpenai decides the GPT identity from the observations.
func decideOpenai(claimed string, obs map[ProbeID]openaiObs) OpenAIIdentity {
	d := OpenAIIdentity{Codes: map[ProbeID]string{}, EffortContradiction: []string{}, ProfileContradiction: []string{}}
	claimedKey := normalizeClaimedModel(claimed)
	named := map[string]bool{}
	for p, o := range obs {
		d.Codes[p] = o.code()
		if o.kind == "named" {
			named[o.model] = true
		}
		d.RelayPrecheckObserved = d.RelayPrecheckObserved || o.kind == "relay_precheck"
	}
	d.NamedConflict = len(named) > 1
	if len(named) == 1 {
		for m := range named {
			d.NamedModel = m
		}
	}
	d.NamedOther = !d.NamedConflict && d.NamedModel != "" && normalizeClaimedModel(d.NamedModel) != claimedKey
	d.Swallowed = obs[ProbeGPTBogus].kind == "accepted"
	if d.Swallowed {
		d.Outcome = "swallowed"
		if d.NamedOther {
			d.Outcome = "named_other"
		}
		return d
	}
	exp, inTable := openaiTable[claimedKey]
	f := openaiFeaturesOf(obs)
	if inTable {
		d.EffortContradiction = openaiEffortContradictions(exp, obs, claimedKey)
		d.ProfileContradiction = openaiProfileContradictions(exp, f)
	}
	informative := false
	for _, o := range obs {
		informative = informative || o.kind == "accepted" || o.kind == "named" || o.kind == "rejected"
	}
	if inTable && informative {
		d.Candidates = []string{}
		for _, key := range openaiTableKeys {
			e := openaiTable[key]
			if len(openaiEffortContradictions(e, obs, key)) == 0 && len(openaiProfileContradictions(e, f)) == 0 {
				d.Candidates = append(d.Candidates, canonicalOfKey(key))
			}
		}
	}
	switch {
	case d.NamedOther:
		d.Outcome = "named_other"
	case len(d.EffortContradiction) > 0 || len(d.ProfileContradiction) > 0:
		d.Outcome = "contradiction"
	case inTable && informative:
		d.Outcome = "consistent"
	default:
		d.Outcome = "no_info"
	}
	return d
}

// collectOpenai runs the three stages one request at a time: bogus alone
// (a dead relay, a refusal or a swallowed effort ends the probe after one
// short request); none, max and trivHigh (a claim outside the table: none
// and max only; an upstream name different from the claim ends the
// probe); trivMedium and the two primeLow samples. Never retried, 90 s in
// total.
func collectOpenai(ctx context.Context, claimed string, send sendFunc, now func() time.Time) OpenAIIdentity {
	deadline := now().Add(openaiTotalTimeout)
	obs := map[ProbeID]openaiObs{}
	calls := 0
	finish := func(status string) OpenAIIdentity {
		d := decideOpenai(claimed, obs)
		d.Status, d.Calls = status, calls
		return d
	}
	stage := func(probes []ProbeID) (refused, stopped bool) {
		for _, p := range probes {
			left := deadline.Sub(now())
			if left < time.Second {
				obs[p] = openaiObs{kind: "error"}
				continue
			}
			calls++
			call, stop := send(ctx, p, min(openaiCallTimeout, left))
			if stop {
				return false, true
			}
			obs[p] = classifyOpenai(call)
			if obs[p].kind == "refused" {
				refused = true
			}
		}
		return refused, false
	}
	if refused, stopped := stage([]ProbeID{ProbeGPTBogus}); refused {
		return finish("refused")
	} else if stopped {
		return finish("ok")
	}
	switch obs[ProbeGPTBogus].kind {
	case "error":
		return finish("endpoint_error")
	case "accepted":
		return finish("ok")
	}
	_, inTable := openaiTable[normalizeClaimedModel(claimed)]
	second := []ProbeID{ProbeGPTNone, ProbeGPTMax}
	if inTable {
		second = append(second, ProbeGPTTrivHigh)
	}
	if refused, stopped := stage(second); refused {
		return finish("refused")
	} else if stopped {
		return finish("ok")
	}
	if !inTable || decideOpenai(claimed, obs).NamedOther {
		return finish("ok")
	}
	if refused, _ := stage([]ProbeID{ProbeGPTTrivMedium, ProbeGPTPrimeLow1, ProbeGPTPrimeLow2}); refused {
		return finish("refused")
	}
	return finish("ok")
}
