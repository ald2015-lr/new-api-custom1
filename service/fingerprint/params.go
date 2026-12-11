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
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// Parameter profiles are data, never code: every reference row stores its
// own ReferenceProfile (FpReference.ParamsProfile), registered once per
// (model, source) pair and sent unchanged by baselines and audits (spec §7.8
// as revised by phase-0 report §5). DefaultReferenceProfile only proposes a
// starting point from the vendor and from whether the model reasons; the
// administrator edits the stored profile when a model accepts a lower
// setting (for example a reasoning effort of "none") or needs larger output
// limits.

// OutputLimits are the output token limits of one reference, per probe
// kind. Each limit bounds visible text and reasoning together, so a model
// that reasons needs far more than the spec's 16/128/512; an answer cut off
// at the limit (finish reason "length") is invalid (phase-0 report §5).
type OutputLimits struct {
	// FC bounds a finite-choice answer; registration also uses it for the L1
	// usage probes of sources without a token counting endpoint.
	FC int `json:"fc"`
	// KBF bounds the answer of one KBF request.
	KBF int `json:"kbf"`
	// Lineup bounds one reply of a same-history lineup turn.
	Lineup int `json:"lineup"`
	// Generation bounds one bank generation request (KBF candidates, FC
	// prompts).
	Generation int `json:"generation"`
}

// ReferenceProfile is the stored parameter profile of one reference source.
type ReferenceProfile struct {
	// UpstreamModel is the model id the source expects when it differs from
	// the reference's model key, for example a router's "vendor/model" id;
	// empty sends the model key.
	UpstreamModel string `json:"upstream_model,omitempty"`
	// Audit is the lowest acceptable profile p1: every baseline and audit
	// request uses it.
	Audit ParamsProfile `json:"audit"`
	// Variant is the mild variation of the fourth KBF stability answer (spec
	// §7.3 step 3): a temperature of 0.7 where the source honours one,
	// otherwise one reasoning step above Audit (phase-0 report §5).
	Variant ParamsProfile `json:"variant"`
	Limits  OutputLimits  `json:"limits"`
}

// Accepted values of the profile fields. ReasoningEffort is mapped by the
// executor onto each protocol's own field; an upstream that does not know a
// level answers 400, which registration reports.
var (
	reasoningEffortValues = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	thinkingModeValues    = []string{"disabled", "adaptive", "between_tools"}
)

// profileMembers are the JSON members of a ReferenceProfile, each mapped
// to the member names of its value when that is an object (nil for a plain
// value). They are read from the struct tags so that they follow the types.
var profileMembers = jsonMembers(reflect.TypeFor[ReferenceProfile]())

// jsonMembers maps the JSON member names of struct type t, read from its
// json tags, to the member names of their own struct values.
func jsonMembers(t reflect.Type) map[string][]string {
	members := map[string][]string{}
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		var nested []string
		if field.Type.Kind() == reflect.Struct {
			nested = slices.Sorted(maps.Keys(jsonMembers(field.Type)))
		}
		members[name] = nested
	}
	return members
}

const (
	// variantTemperature is the spec's mild variation (spec §7.3 step 3).
	variantTemperature    = 0.7
	maxProfileTemperature = 2
	minOutputLimit        = 1
	maxOutputLimit        = 200_000
)

// Default output limits. A model that reasons, even at its lowest effort,
// spends reasoning tokens before it answers: phase-0 report §5 found 512
// output tokens needed for a one-word answer and up to about 4,000
// reasoning tokens for one KBF question, so the limits leave room for the
// 99th percentile rather than the median. A limit is a cap, not a cost: the
// model stops when it has answered.
var (
	plainOutputLimits = OutputLimits{FC: 32, KBF: 128, Lineup: 512, Generation: 4096}
	// OpenAI reasoning models at effort "low".
	openAIReasoningLimits = OutputLimits{FC: 1024, KBF: 2048, Lineup: 2048, Generation: 16000}
	// Anthropic models with adaptive thinking.
	anthropicReasoningLimits = OutputLimits{FC: 1024, KBF: 4096, Lineup: 4096, Generation: 16000}
	// Google's thinking models think even at their lowest effort and
	// occasionally spend about 4,000 reasoning tokens on one KBF question;
	// measured at "minimal", not yet at "low".
	googleReasoningLimits = OutputLimits{FC: 1024, KBF: 8192, Lineup: 8192, Generation: 16000}
)

// DefaultReferenceProfile proposes the profile of a new reference from its
// vendor, source type and whether the model reasons, following the p1 table
// of phase-0 report §5 without naming any model:
//
//	openai, reasoning      audit effort low; variant effort medium (the
//	                       model accepts no temperature but its default)
//	openai, no reasoning   audit effort none; variant temperature 0.7
//	anthropic, reasoning   audit adaptive thinking + effort low; variant
//	                       effort medium (temperature is rejected with
//	                       thinking, and a router drops it)
//	anthropic, no reasoning audit thinking disabled; variant adaptive
//	                       thinking + effort low
//	google, reasoning      audit effort low (accepted by every Gemini level
//	                       model); variant effort low, temperature 0.7
//	google, no reasoning   audit model defaults; variant temperature 0.7
//
// An unknown vendor gets empty parameters. The output limits leave room
// for reasoning whenever the audit or the variant profile reasons. The
// behaviour of Anthropic's and Google's official APIs was not measured in
// phase 0, so the same table serves both source types; only the
// temperature flag differs where a router is known to drop it.
func DefaultReferenceProfile(vendor, sourceType string, reasoning bool) ReferenceProfile {
	viaRouter := sourceType == SourceTypeOpenRouter
	switch vendor {
	case VendorOpenAI:
		if reasoning {
			return ReferenceProfile{
				Audit:   ParamsProfile{ReasoningEffort: "low", OmitTemperature: true},
				Variant: ParamsProfile{ReasoningEffort: "medium", OmitTemperature: true},
				Limits:  openAIReasoningLimits,
			}
		}
		return ReferenceProfile{
			Audit:   ParamsProfile{ReasoningEffort: "none"},
			Variant: ParamsProfile{ReasoningEffort: "none", Temperature: common.GetPointer(variantTemperature)},
			Limits:  plainOutputLimits,
		}
	case VendorAnthropic:
		if reasoning {
			return ReferenceProfile{
				Audit:   ParamsProfile{Thinking: "adaptive", ReasoningEffort: "low", OmitTemperature: true},
				Variant: ParamsProfile{Thinking: "adaptive", ReasoningEffort: "medium", OmitTemperature: true},
				Limits:  anthropicReasoningLimits,
			}
		}
		return ReferenceProfile{
			Audit:   ParamsProfile{Thinking: "disabled", OmitTemperature: viaRouter},
			Variant: ParamsProfile{Thinking: "adaptive", ReasoningEffort: "low", OmitTemperature: true},
			Limits:  anthropicReasoningLimits,
		}
	case VendorGoogle:
		if reasoning {
			return ReferenceProfile{
				Audit:   ParamsProfile{ReasoningEffort: "low"},
				Variant: ParamsProfile{ReasoningEffort: "low", Temperature: common.GetPointer(variantTemperature)},
				Limits:  googleReasoningLimits,
			}
		}
		return ReferenceProfile{
			Variant: ParamsProfile{Temperature: common.GetPointer(variantTemperature)},
			Limits:  plainOutputLimits,
		}
	}
	if reasoning {
		return ReferenceProfile{Limits: anthropicReasoningLimits}
	}
	return ReferenceProfile{Limits: plainOutputLimits}
}

// Validate checks every field of the profile and returns a *common.Message
// naming the first invalid one.
func (p ReferenceProfile) Validate() error {
	if p.UpstreamModel != "" && (len(p.UpstreamModel) > maxModelLen ||
		strings.ContainsFunc(p.UpstreamModel, func(r rune) bool { return r <= ' ' || r == 0x7f })) {
		return common.NewMessage("Model name {{model}} is invalid", map[string]any{"model": p.UpstreamModel})
	}
	for _, params := range []struct {
		name    string
		profile ParamsProfile
	}{{"audit", p.Audit}, {"variant", p.Variant}} {
		if effort := params.profile.ReasoningEffort; effort != "" && !slices.Contains(reasoningEffortValues, effort) {
			return common.NewMessage("Reasoning effort of the {{profile}} parameters must be one of: {{values}}",
				map[string]any{"profile": params.name, "values": strings.Join(reasoningEffortValues, ", ")})
		}
		if thinking := params.profile.Thinking; thinking != "" && !slices.Contains(thinkingModeValues, thinking) {
			return common.NewMessage("Thinking mode of the {{profile}} parameters must be one of: {{values}}",
				map[string]any{"profile": params.name, "values": strings.Join(thinkingModeValues, ", ")})
		}
		// Written so that NaN fails the range check.
		if t := params.profile.Temperature; t != nil && !(*t >= 0 && *t <= maxProfileTemperature) {
			return common.NewMessage("Temperature of the {{profile}} parameters must be between 0 and 2",
				map[string]any{"profile": params.name})
		}
	}
	for _, limit := range []struct {
		name  string
		value int
	}{
		{"fc", p.Limits.FC},
		{"kbf", p.Limits.KBF},
		{"lineup", p.Limits.Lineup},
		{"generation", p.Limits.Generation},
	} {
		if limit.value < minOutputLimit || limit.value > maxOutputLimit {
			return common.NewMessage("Output token limit {{name}} must be an integer between {{min}} and {{max}}",
				map[string]any{"name": limit.name, "min": minOutputLimit, "max": maxOutputLimit})
		}
	}
	return nil
}

// ParseReferenceProfile decodes and validates a stored profile. Members
// the profile does not have are rejected: profiles are edited by hand, and
// a misspelt member would otherwise silently leave a parameter at the
// model's default.
func ParseReferenceProfile(text string) (ReferenceProfile, error) {
	invalidJSON := common.NewMessage("The parameter profile is not valid JSON")
	var members map[string]common.RawMessage
	if err := common.UnmarshalJsonStr(text, &members); err != nil {
		return ReferenceProfile{}, invalidJSON
	}
	for name, raw := range members {
		nestedNames, known := profileMembers[name]
		if !known {
			return ReferenceProfile{}, common.NewMessage("Unknown parameter profile field: {{field}}",
				map[string]any{"field": name})
		}
		if nestedNames == nil {
			continue
		}
		var nested map[string]common.RawMessage
		if err := common.Unmarshal(raw, &nested); err != nil {
			return ReferenceProfile{}, invalidJSON
		}
		for key := range nested {
			if !slices.Contains(nestedNames, key) {
				return ReferenceProfile{}, common.NewMessage("Unknown parameter profile field: {{field}}",
					map[string]any{"field": name + "." + key})
			}
		}
	}
	var p ReferenceProfile
	if err := common.UnmarshalJsonStr(text, &p); err != nil {
		return ReferenceProfile{}, invalidJSON
	}
	if err := p.Validate(); err != nil {
		return ReferenceProfile{}, err
	}
	return p, nil
}

// ReferenceProfileOf returns the profile of ref. A row without a stored
// profile gets DefaultReferenceProfile for a reasoning model, whose larger
// output limits cannot cut an answer short.
func ReferenceProfileOf(ref *model.FpReference) (ReferenceProfile, error) {
	if ref == nil {
		return ReferenceProfile{}, errors.New("fingerprint: nil reference")
	}
	if strings.TrimSpace(ref.ParamsProfile) == "" {
		return DefaultReferenceProfile(ref.Vendor, ref.SourceType, true), nil
	}
	return ParseReferenceProfile(ref.ParamsProfile)
}

// RequestModel is the model name to send to the reference source whose
// model key is modelKey.
func (p ReferenceProfile) RequestModel(modelKey string) string {
	if p.UpstreamModel != "" {
		return p.UpstreamModel
	}
	return modelKey
}

// SubstituteProfile is the profile a discriminator reference (vendor
// subVendor, own profile sub) answers with while it stands in for a target
// (vendor targetVendor, profile target) during registration: KBF
// discrimination and the substitution pools (spec §8.1–§8.2).
//
// A substitute behind a dishonest channel receives the target's audit
// parameters, and phase-0 report §6.3 showed that answering with the
// substitute's own lowest setting overstates discrimination (a cheaper
// model with thinking switched off disagreed far more often than with the
// target's parameters). So a substitute of the same vendor answers with the
// target's Audit parameters, keeping its own temperature restriction, with
// the larger of both limits so the borrowed reasoning is not cut short. A
// substitute of another vendor cannot take the target's parameters (the
// vocabularies differ), so it answers with its own Audit parameters and
// limits, as a protocol-converting channel would send its cheapest
// setting. Variant is the substitute's own; UpstreamModel is the
// substitute's.
func SubstituteProfile(target ReferenceProfile, targetVendor string, sub ReferenceProfile, subVendor string) ReferenceProfile {
	out := ReferenceProfile{
		UpstreamModel: sub.UpstreamModel,
		Audit:         cloneParams(sub.Audit),
		Variant:       cloneParams(sub.Variant),
		Limits:        sub.Limits,
	}
	if targetVendor == "" || targetVendor != subVendor {
		return out
	}
	out.Audit = cloneParams(target.Audit)
	out.Audit.OmitTemperature = out.Audit.OmitTemperature || sub.Audit.OmitTemperature
	out.Limits = OutputLimits{
		FC:         max(target.Limits.FC, sub.Limits.FC),
		KBF:        max(target.Limits.KBF, sub.Limits.KBF),
		Lineup:     max(target.Limits.Lineup, sub.Limits.Lineup),
		Generation: max(target.Limits.Generation, sub.Limits.Generation),
	}
	return out
}

// cloneParams copies p so that the copy does not share its temperature.
func cloneParams(p ParamsProfile) ParamsProfile {
	if p.Temperature != nil {
		p.Temperature = common.GetPointer(*p.Temperature)
	}
	return p
}
