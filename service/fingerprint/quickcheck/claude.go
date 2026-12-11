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
src/identity-signals/claude-api-behavior.ts, claude-output-cap.ts and
claude-signature-header.ts, Copyright (C) 2026 BazaarLink, licensed under
the GNU Affero General Public License version 3 (declared AGPL-3.0-only).
Ported to Go and modified by new-api contributors on 2026-12-11. Because of
these portions, this file may be used only under version 3 of the License,
not a later one.
*/
package quickcheck

import (
	"context"
	"encoding/base64"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Claude API behaviour: a relay can inject a hidden system prompt, but it
// cannot change how the upstream validates a request. Sent a parameter the
// served model does not support, the upstream 400 names the served model,
// and the accept/reject pattern of two requests separates the five newest
// models even when a relay masks the error text. Needs the Anthropic
// Messages protocol. Codes and canonical ids only.

const (
	claudeBehaviorCallTimeout = 15 * time.Second
	claudeBehaviorStageBudget = 15 * time.Second
	claudeMinCall             = time.Second
)

var (
	claudeStage1 = []ProbeID{ProbeClaudeBetweenTools, ProbeClaudeForcedTool}
	claudeStage2 = []ProbeID{ProbeClaudeTemperature, ProbeClaudeComputerTool, ProbeClaudeSpeedFast}
	// claudeNamedOnly: platforms answer these the same for every model
	// unless the error names one.
	claudeNamedOnly = []ProbeID{ProbeClaudeComputerTool, ProbeClaudeSpeedFast}
)

// behaviorCode is the class of one behaviour answer; model is set for named.
type behaviorCode struct {
	kind  string // accepted named generic generic_v1 masked rejected_other unavailable refused error
	model string
}

var (
	behaviorNamedRe   = regexp.MustCompile(`(?:^|[\s:'"(])'?(claude-[a-z]+-\d+(?:-\d+)?(?:-\d{8})?)'?\s+(?:does not support|requires)\b`)
	behaviorNamedOnRe = regexp.MustCompile(`\bnot supported on (?:anthropic/)?(claude-[a-z]+-\d+(?:[.-]\d+)?(?:-\d{8})?)\b`)
	behaviorGenericV1 = regexp.MustCompile(`type "tool" and "any" are not supported for this model`)
	behaviorGeneric   = regexp.MustCompile(`is not supported for this model|does not match any of the expected tags`)
	maskedRe          = regexp.MustCompile(`(?i)upstream request failed|^\s*request failed`)
)

func classifyBehavior(c *Call) behaviorCode {
	switch {
	case c == nil || c.GatewayError:
		return behaviorCode{kind: "error"}
	case isRefusal(c):
		return behaviorCode{kind: "refused"}
	case c.Status >= 200 && c.Status < 300:
		if c.OK {
			return behaviorCode{kind: "accepted"}
		}
		return behaviorCode{kind: "error"}
	case c.Status == 404:
		return behaviorCode{kind: "unavailable"}
	case c.Status == 400 || c.Status == 422:
		msg := errorMessage(c)
		m := behaviorNamedRe.FindStringSubmatch(msg)
		if m == nil {
			m = behaviorNamedOnRe.FindStringSubmatch(msg)
		}
		if m != nil {
			if model := headerModelToCanonical(strings.ReplaceAll(m[1], ".", "-")); model != "" {
				return behaviorCode{kind: "named", model: model}
			}
		}
		switch {
		case behaviorGenericV1.MatchString(msg):
			return behaviorCode{kind: "generic_v1"}
		case behaviorGeneric.MatchString(msg):
			return behaviorCode{kind: "generic"}
		case maskedRe.MatchString(msg):
			return behaviorCode{kind: "masked"}
		}
		return behaviorCode{kind: "rejected_other"}
	}
	return behaviorCode{kind: "error"}
}

// behaviorRow is the measured outcome per stage-1/temperature probe.
type behaviorRow map[ProbeID][]string

var behaviorOlder = behaviorRow{ProbeClaudeBetweenTools: {"generic"}, ProbeClaudeForcedTool: {"accepted"}, ProbeClaudeTemperature: {"accepted"}}

// behaviorTable: "self" is a 400 that names the model itself.
var behaviorTable = map[string]behaviorRow{
	"anthropic/claude-fable-5.1":  {ProbeClaudeBetweenTools: {"generic"}, ProbeClaudeForcedTool: {"generic_v1"}, ProbeClaudeTemperature: {"accepted"}},
	"anthropic/claude-fable-5.2":  {ProbeClaudeBetweenTools: {"self"}, ProbeClaudeForcedTool: {"self"}, ProbeClaudeTemperature: {"self"}},
	"anthropic/claude-opus-5.5":   {ProbeClaudeBetweenTools: {"self"}, ProbeClaudeForcedTool: {"self"}, ProbeClaudeTemperature: {"accepted"}},
	"anthropic/claude-sonnet-5.5": {ProbeClaudeBetweenTools: {"accepted"}, ProbeClaudeForcedTool: {"self"}, ProbeClaudeTemperature: {"self"}},
	"anthropic/claude-haiku-5.5":  {ProbeClaudeBetweenTools: {"self"}, ProbeClaudeForcedTool: {"accepted"}, ProbeClaudeTemperature: {"self"}},
	"anthropic/claude-fable-5":    behaviorOlder,
	"anthropic/claude-opus-5":     behaviorOlder,
	"anthropic/claude-sonnet-5":   behaviorOlder,
	"anthropic/claude-opus-4.8":   behaviorOlder,
	"anthropic/claude-opus-4.7":   behaviorOlder,
	"anthropic/claude-opus-4.6":   behaviorOlder,
	"anthropic/claude-sonnet-4.6": behaviorOlder,
	"anthropic/claude-opus-4.5":   behaviorOlder,
	"anthropic/claude-haiku-4.5":  behaviorOlder,
	"anthropic/claude-sonnet-4.5": behaviorOlder,
}

// behaviorModels is the table's models in a stable order.
var behaviorModels = func() []string {
	models := make([]string, 0, len(behaviorTable))
	for m := range behaviorTable {
		models = append(models, m)
	}
	slices.Sort(models)
	return models
}()

// ClaudeBehavior is the reading of the API-behaviour requests.
type ClaudeBehavior struct {
	Status      string             `json:"status"` // ok | refused | endpoint_error
	Codes       map[ProbeID]string `json:"codes"`
	Informative int                `json:"informative"`
	Candidates  []string           `json:"candidates"`
	Decided     string             `json:"decided"`
	Strength    string             `json:"strength"` // named | pattern | ""
	Conflict    bool               `json:"conflict"`
	Sanitized   bool               `json:"sanitized"`
	Stage2      bool               `json:"stage2"`
	Calls       int                `json:"calls"`
	Stop        string             `json:"stop"` // both_accepted | budget | ""
}

func behaviorCompatible(model string, probe ProbeID, code behaviorCode) (bool, bool) {
	if code.kind == "named" {
		return code.model == model, true
	}
	if slices.Contains(claudeNamedOnly, probe) {
		return false, false
	}
	row, ok := behaviorTable[model]
	if !ok {
		return false, false
	}
	exp := row[probe]
	switch code.kind {
	case "accepted":
		return slices.Contains(exp, "accepted"), true
	case "generic":
		return slices.Contains(exp, "generic"), true
	case "generic_v1", "masked", "rejected_other":
		return slices.ContainsFunc(exp, func(e string) bool { return e != "accepted" }), true
	}
	return false, false
}

var behaviorRejected = []string{"generic", "generic_v1", "masked", "rejected_other"}

// decideClaudeBehavior decides from the observations: a single name wins,
// two names conflict, nothing rejected means the relay drops parameters,
// else the table models compatible with every observation (decided with
// one candidate and two informative observations).
func decideClaudeBehavior(obs map[ProbeID]behaviorCode) ClaudeBehavior {
	d := ClaudeBehavior{Codes: map[ProbeID]string{}, Candidates: []string{}}
	named := map[string]bool{}
	for p, c := range obs {
		if c.kind == "named" {
			d.Codes[p] = "named:" + c.model
			named[c.model] = true
			d.Informative++
			continue
		}
		d.Codes[p] = c.kind
		if c.kind == "error" || c.kind == "unavailable" || c.kind == "refused" {
			continue
		}
		if !slices.Contains(claudeNamedOnly, p) {
			d.Informative++
		}
	}
	if len(named) > 1 {
		d.Conflict = true
		return d
	}
	if len(named) == 1 {
		for m := range named {
			d.Candidates, d.Decided, d.Strength = []string{m}, m, "named"
		}
		return d
	}
	anyRejected, accepted := false, false
	for _, c := range obs {
		anyRejected = anyRejected || slices.Contains(behaviorRejected, c.kind)
		accepted = accepted || c.kind == "accepted"
	}
	if !anyRejected {
		d.Informative, d.Sanitized = 0, accepted
		return d
	}
	var candidates []string
	for _, model := range behaviorModels {
		ok := true
		for p, c := range obs {
			if compatible, informative := behaviorCompatible(model, p, c); informative && !compatible {
				ok = false
				break
			}
		}
		if ok {
			candidates = append(candidates, model)
		}
	}
	if d.Informative > 0 {
		d.Candidates = candidates
	}
	if len(candidates) == 1 && d.Informative >= 2 {
		d.Decided, d.Strength = candidates[0], "pattern"
	}
	return d
}

// collectClaudeBehavior sends stage 1 (two requests) and, only when it did
// not decide, stage 2 (three; the channel path skips the two that need
// anthropic-beta). One request at a time, never retried, within the 15 s
// stage budget. It stops early when stage 1 decided, both stage-1 requests
// were accepted, the budget is spent, a refusal comes back, or the first
// request fails outright.
func collectClaudeBehavior(ctx context.Context, send sendFunc, path Path, now func() time.Time) ClaudeBehavior {
	start := now()
	obs := map[ProbeID]behaviorCode{}
	calls, stage2 := 0, false
	finish := func(status, stop string) ClaudeBehavior {
		d := decideClaudeBehavior(obs)
		d.Status, d.Stage2, d.Calls, d.Stop = status, stage2, calls, stop
		return d
	}
	run := func(p ProbeID) string {
		remaining := claudeBehaviorStageBudget - now().Sub(start)
		if remaining < claudeMinCall {
			return "budget"
		}
		calls++
		call, stopped := send(ctx, p, min(claudeBehaviorCallTimeout, remaining))
		if stopped {
			return "stopped"
		}
		code := classifyBehavior(call)
		obs[p] = code
		if code.kind == "refused" {
			return "refused"
		}
		if calls == 1 && code.kind == "error" {
			return "dead"
		}
		return ""
	}
	for _, p := range claudeStage1 {
		switch run(p) {
		case "refused":
			return finish("refused", "")
		case "dead":
			return finish("endpoint_error", "")
		case "budget":
			return finish("ok", "budget")
		case "stopped":
			return finish("ok", "cancelled")
		}
	}
	if first := decideClaudeBehavior(obs); first.Decided != "" || first.Conflict {
		return finish("ok", "")
	}
	if obs[ProbeClaudeBetweenTools].kind == "accepted" && obs[ProbeClaudeForcedTool].kind == "accepted" {
		return finish("ok", "both_accepted")
	}
	if claudeBehaviorStageBudget-now().Sub(start) < claudeMinCall {
		return finish("ok", "budget")
	}
	stage2 = true
	for _, p := range claudeStage2 {
		if path == PathChannel && slices.Contains(claudeNamedOnly, p) {
			continue
		}
		switch run(p) {
		case "refused":
			return finish("refused", "")
		case "budget":
			return finish("ok", "budget")
		case "stopped":
			return finish("ok", "cancelled")
		}
	}
	return finish("ok", "")
}

// ---------------------------------------------------------------------------
// Output cap
// ---------------------------------------------------------------------------

// Sent max_tokens far above any limit, the upstream answers with the
// served model's own output cap (and on the direct API its dated id).
var outputCapModels = map[string][]string{
	"64000":    {"anthropic/claude-haiku-4.5", "anthropic/claude-sonnet-4.5", "anthropic/claude-opus-4.5"},
	"128000":   {"anthropic/claude-opus-4.6", "anthropic/claude-sonnet-4.6", "anthropic/claude-opus-4.7", "anthropic/claude-opus-4.8"},
	"accepted": {"anthropic/claude-opus-5", "anthropic/claude-sonnet-5", "anthropic/claude-fable-5", "anthropic/claude-fable-5.1", "anthropic/claude-fable-5.2", "anthropic/claude-opus-5.5", "anthropic/claude-sonnet-5.5", "anthropic/claude-haiku-5.5"},
}

var outputCapRe = regexp.MustCompile(`(?i)max_tokens:\s*\d+\s*>\s*(\d+),\s*which is the maximum allowed number of output tokens(?: for\s+'?([a-z0-9.*_-]+))?`)

// ClaudeOutputCap is the reading of the output-cap request.
type ClaudeOutputCap struct {
	Kind       string   `json:"kind"` // cap accepted masked rejected_other unavailable refused error
	Cap        int      `json:"cap"`
	NamedModel string   `json:"named_model"`
	Candidates []string `json:"candidates"`
}

func classifyOutputCap(c *Call) ClaudeOutputCap {
	out := ClaudeOutputCap{Candidates: []string{}}
	switch {
	case c == nil || c.GatewayError:
		out.Kind = "error"
	case isRefusal(c):
		out.Kind = "refused"
	case c.Status >= 200 && c.Status < 300:
		if c.OK {
			out.Kind, out.Candidates = "accepted", slices.Clone(outputCapModels["accepted"])
		} else {
			out.Kind = "error"
		}
	case c.Status == 404:
		out.Kind = "unavailable"
	case c.Status == 400 || c.Status == 422:
		msg := errorMessage(c)
		if m := outputCapRe.FindStringSubmatch(msg); m != nil {
			out.Kind = "cap"
			out.Cap, _ = strconv.Atoi(m[1])
			out.NamedModel = headerModelToCanonical(strings.ReplaceAll(strings.ToLower(m[2]), ".", "-"))
			if out.NamedModel != "" {
				out.Candidates = []string{out.NamedModel}
			} else if list, ok := outputCapModels[m[1]]; ok {
				out.Candidates = slices.Clone(list)
			}
			return out
		}
		if maskedRe.MatchString(msg) {
			out.Kind = "masked"
		} else {
			out.Kind = "rejected_other"
		}
	default:
		out.Kind = "error"
	}
	return out
}

// outputCapContradicts reports whether the reading contradicts the claim:
// 1 yes, 0 no, -1 no information.
func outputCapContradicts(sig *ClaudeOutputCap, claim string) int {
	if sig == nil || claim == "" || sig.Kind != "cap" && sig.Kind != "accepted" {
		return -1
	}
	known := false
	for _, list := range outputCapModels {
		known = known || slices.Contains(list, claim)
	}
	if !known && sig.NamedModel == "" || len(sig.Candidates) == 0 {
		return -1
	}
	if slices.Contains(sig.Candidates, claim) {
		return 0
	}
	return 1
}

// ---------------------------------------------------------------------------
// Signature header
// ---------------------------------------------------------------------------

// A thinking signature is base64 protobuf: [1 = envelope version] [2 =
// sealed body]; the sealed body's first field is a plain header whose field
// 6 is the model id for the 4.5 – 5.0 generations. Only the envelope
// version, a Claude model id and the compact flag ever leave this code; the
// header's account id and UUIDs are never returned, stored or logged.

const maxSignatureChars = 64_000

var (
	signatureModelRe  = regexp.MustCompile(`^claude-[a-z0-9]+(?:-[a-z0-9]+){1,6}$`)
	signatureBase64Re = regexp.MustCompile(`^[A-Za-z0-9+/_-]+={0,2}$`)
)

type pbField struct {
	f, wt int
	v     uint64
	bytes []byte
}

func readVarint(b []byte, i int) (uint64, int, bool) {
	var x uint64
	shift := uint(0)
	for range 8 {
		if i >= len(b) {
			return 0, 0, false
		}
		c := b[i]
		i++
		x += uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return x, i, true
		}
		shift += 7
	}
	return 0, 0, false
}

// parseProto is a strict parse: any malformed field ends in nil.
func parseProto(b []byte) []pbField {
	out := []pbField{}
	for i := 0; i < len(b); {
		tag, j, ok := readVarint(b, i)
		if !ok {
			return nil
		}
		i = j
		f, wt := int(tag/8), int(tag&7)
		if f < 1 {
			return nil
		}
		switch wt {
		case 0:
			v, j, ok := readVarint(b, i)
			if !ok {
				return nil
			}
			out = append(out, pbField{f: f, wt: wt, v: v})
			i = j
		case 2:
			n, j, ok := readVarint(b, i)
			if !ok || n > uint64(len(b)) || j+int(n) > len(b) {
				return nil
			}
			out = append(out, pbField{f: f, wt: wt, bytes: b[j : j+int(n)]})
			i = j + int(n)
		case 5:
			if i+4 > len(b) {
				return nil
			}
			i += 4
		case 1:
			if i+8 > len(b) {
				return nil
			}
			i += 8
		default:
			return nil
		}
	}
	return out
}

func findField(fields []pbField, f, wt int) *pbField {
	for i := range fields {
		if fields[i].f == f && fields[i].wt == wt {
			return &fields[i]
		}
	}
	return nil
}

// SignatureHeader is the readable header of one signature.
type SignatureHeader struct {
	Envelope *int
	Model    string
	Compact  bool
}

// decodeSignatureHeader reads the header; nil for anything that is not a
// signature.
func decodeSignatureHeader(sig string) *SignatureHeader {
	if len(sig) < 16 || len(sig) > maxSignatureChars || !signatureBase64Re.MatchString(sig) {
		return nil
	}
	normalized := strings.NewReplacer("-", "+", "_", "/").Replace(sig)
	buf, err := base64.StdEncoding.DecodeString(normalized)
	if err != nil {
		buf, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(normalized, "="))
		if err != nil {
			return nil
		}
	}
	top := parseProto(buf)
	if top == nil {
		return nil
	}
	sealed := findField(top, 2, 2)
	if sealed == nil {
		return nil
	}
	body := parseProto(sealed.bytes)
	if body == nil {
		return nil
	}
	headerField := findField(body, 1, 2)
	if headerField == nil {
		return nil
	}
	header := parseProto(headerField.bytes)
	if header == nil || findField(header, 8, 2) == nil {
		return nil
	}
	h := &SignatureHeader{}
	if env := findField(top, 1, 0); env != nil {
		v := int(env.v)
		h.Envelope = &v
	}
	name := findField(header, 6, 2)
	h.Compact = name == nil
	if name != nil && len(name.bytes) <= 64 {
		// latin1: one byte per character.
		runes := make([]rune, len(name.bytes))
		for i, b := range name.bytes {
			runes[i] = rune(b)
		}
		if s := string(runes); signatureModelRe.MatchString(s) {
			h.Model = s
		}
	}
	return h
}

// SignatureSummary is what the run's signatures say: counts and canonical
// model ids only.
type SignatureSummary struct {
	N          int      `json:"n"`
	Unreadable int      `json:"unreadable"`
	Models     []string `json:"models"`
	Compact    int      `json:"compact"`
}

// summarizeSignatures reads at most 20 signatures; nil without any.
func summarizeSignatures(signatures []string) *SignatureSummary {
	var list []string
	for _, s := range signatures {
		if s != "" {
			list = append(list, s)
		}
	}
	list = list[:min(len(list), 20)]
	if len(list) == 0 {
		return nil
	}
	s := &SignatureSummary{N: len(list), Models: []string{}}
	for _, sig := range list {
		h := decodeSignatureHeader(sig)
		if h == nil {
			s.Unreadable++
			continue
		}
		if h.Compact {
			s.Compact++
		}
		if c := headerModelToCanonical(h.Model); c != "" && !slices.Contains(s.Models, c) {
			s.Models = append(s.Models, c)
		}
	}
	slices.Sort(s.Models)
	return s
}
