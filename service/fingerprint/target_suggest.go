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
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/reasoning"
)

// fingerprintLineTags are the leading line tags of a site model name:
// every "[...]" or "【...】" at its start, with spaces between them. One tag
// is the pattern of model/pricing_default.go (modelLineTagPattern), kept
// here so that this feature does not edit a billing-gated file.
var fingerprintLineTags = regexp.MustCompile(`^(?:\s*(?:\[[^\]]+\]|【[^】]+】))+\s*`)

// Further patterns of normalizeRealModel: a date suffix, two small numbers
// joined by "-" (a version written 4-7 for 4.7), and the vendor prefixes a
// name may carry.
var (
	realModelDateSuffix    = regexp.MustCompile(`-(?:\d{8}|\d{4}-\d{2}-\d{2})$`)
	realModelDashedVersion = regexp.MustCompile(`(^|[^0-9])(\d{1,2})-(\d{1,2})($|[^0-9])`)
	realModelPrefixes      = []string{"google/", "anthropic/", "openai/", "models/"}
)

// stripLineTags is name without its leading line tags, trimmed.
func stripLineTags(name string) string {
	return strings.TrimSpace(fingerprintLineTags.ReplaceAllString(name, ""))
}

// Evidence of RealModelOf besides the channel mapping and the line tag: the
// name itself.
const SuggestionEvidenceName = "name"

// normalizeRealModel is the comparable form of a model name: trimmed;
// without its leading line tags; without one leading vendor prefix
// (google/, anthropic/, openai/, models/); reasoning.BaseModelName; lower
// case; without a trailing -YYYYMMDD or -YYYY-MM-DD; and with a "-" between
// two 1-2 digit numbers written "." ("claude-opus-4-7" and
// "claude-opus-4.7" are one model).
func normalizeRealModel(s string) string {
	s = stripLineTags(s)
	for _, prefix := range realModelPrefixes {
		if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
			s = s[len(prefix):]
			break
		}
	}
	s = strings.ToLower(strings.TrimSpace(reasoning.BaseModelName(s)))
	// An "@..." effort modifier the reasoning settings may not know.
	s, _, _ = strings.Cut(s, "@")
	s = realModelDateSuffix.ReplaceAllString(s, "")
	for {
		next := realModelDashedVersion.ReplaceAllString(s, "$1$2.$3$4")
		if next == s {
			return s
		}
		s = next
	}
}

// RealModelOf is the model a site name most likely serves, and why: the
// upstream model most of its channels map it to, when that differs from the
// name ("channel_mapping"), else the name without its leading tags
// ("line_tag"), else the name itself ("name"). Both are normalized by
// normalizeRealModel. A tie between upstreams is never channel_mapping.
// "" when the name is empty after normalization.
func RealModelOf(name string, upstreams []string) (string, string) {
	counts := map[string]int{}
	for _, upstream := range upstreams {
		if upstream == "" || upstream == name {
			counts[""]++
			continue
		}
		counts[normalizeRealModel(upstream)]++
	}
	best, bestCount, tie := "", 0, false
	for key, count := range counts {
		switch {
		case count > bestCount:
			best, bestCount, tie = key, count, false
		case count == bestCount:
			tie = true
		}
	}
	if best != "" && !tie {
		return best, SuggestionEvidenceChannelMapping
	}
	model := normalizeRealModel(name)
	if model == "" {
		return "", ""
	}
	if stripLineTags(name) != strings.TrimSpace(name) {
		return model, SuggestionEvidenceLineTag
	}
	return model, SuggestionEvidenceName
}

// VendorOf is the vendor of a real model: google for gemini*, anthropic for
// claude*, openai for gpt-*, chatgpt*, o1*, o3* and o4*; "" otherwise.
func VendorOf(model string) string {
	model = strings.ToLower(model)
	switch {
	case strings.HasPrefix(model, "gemini"):
		return VendorGoogle
	case strings.HasPrefix(model, "claude"):
		return VendorAnthropic
	case slices.ContainsFunc([]string{"gpt-", "chatgpt", "o1", "o3", "o4"}, func(p string) bool { return strings.HasPrefix(model, p) }):
		return VendorOpenAI
	}
	return ""
}

// Values of TargetSuggestion and its members.
const (
	// SuggestionNameInvalid: the name fails the audit target name rule.
	SuggestionNameInvalid = "name_invalid"
	// SuggestionEvidenceChannelMapping: a candidate channel's model mapping
	// leads to the key; SuggestionEvidenceLineTag: the name without its
	// line tag is the key.
	SuggestionEvidenceChannelMapping = "channel_mapping"
	SuggestionEvidenceLineTag        = "line_tag"
	// SuggestionMappingUnreadable and SuggestionMappingCycle say why a
	// channel's upstream model is unknown.
	SuggestionMappingUnreadable = "unreadable"
	SuggestionMappingCycle      = "cycle"
)

const (
	// suggestionMaxChannels bounds the channels a suggestion lists.
	suggestionMaxChannels = 64
	// targetNameMaxBytes is the size of the audit target name columns.
	targetNameMaxBytes = 128
)

// TargetSuggestion is what root sees for a site name before adding or
// converting a target.
type TargetSuggestion struct {
	Name               string                  `json:"name"`
	StrippedName       string                  `json:"stripped_name"`
	Served             bool                    `json:"served"`
	Auditable          bool                    `json:"auditable"`
	NotAuditableReason string                  `json:"not_auditable_reason"` // "" | name_invalid
	GeminiNameValid    bool                    `json:"gemini_name_valid"`
	AuditGroup         string                  `json:"audit_group"`
	AuditAccountActive bool                    `json:"audit_account_active"`
	ExistingTarget     *SuggestionTarget       `json:"existing_target"`
	SuggestedVendor    string                  `json:"suggested_vendor"`
	Channels           []SuggestionChannel     `json:"channels"`
	Suggestions        []BaselineKeySuggestion `json:"suggestions"`
	Unmatched          []string                `json:"unmatched"`
}

// SuggestionTarget is the audit target that already uses the site name.
type SuggestionTarget struct {
	ID               int64  `json:"id"`
	ModelKey         string `json:"model_key"`
	BaselineModelKey string `json:"baseline_model_key"`
	Legacy           bool   `json:"legacy"` // ModelKey != PublicName and BaselineModelKey == ""
}

// SuggestionChannel is a channel that serves the site name in the audit
// group, with the upstream model its model mapping sends.
type SuggestionChannel struct {
	ChannelID     int    `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	UpstreamModel string `json:"upstream_model"` // "" when the mapping is unreadable or cyclic
	MappingError  string `json:"mapping_error"`  // "" | unreadable | cycle
}

// BaselineKeySuggestion is one model key the site name may be audited
// against: the references that match it, its audit baseline and the
// enabled targets already sharing it.
type BaselineKeySuggestion struct {
	BaselineModelKey string              `json:"baseline_model_key"`
	Evidence         []string            `json:"evidence"` // channel_mapping | line_tag
	Channels         int                 `json:"channels"` // candidate channels whose mapping leads here
	References       []SuggestionRef     `json:"references"`
	Baseline         *SuggestionBaseline `json:"baseline"` // null without an active or stale baseline
	SharingTargets   int                 `json:"sharing_targets"`
}

// SuggestionRef is an enabled reference of a suggested key.
type SuggestionRef struct {
	ID            int64  `json:"id"`
	Role          string `json:"role"`
	SourceType    string `json:"source_type"`
	Vendor        string `json:"vendor"`
	UpstreamModel string `json:"upstream_model"`
}

// SuggestionBaseline is the baseline audits of a suggested key would use
// (SelectAuditBaseline), fresh as AuditedModels judges it.
type SuggestionBaseline struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	Fresh      bool   `json:"fresh"`
	SourceType string `json:"source_type"`
	Protocol   string `json:"protocol"`
}

// SuggestTarget answers the suggestion for site name name, audited in
// group auditGroup (empty for "default"), at now. It suggests and never saves:
// root confirms the baseline key.
func SuggestTarget(name, auditGroup string, now int64) (TargetSuggestion, error) {
	s := TargetSuggestion{
		Name:            name,
		StrippedName:    stripLineTags(name),
		Auditable:       true,
		GeminiNameValid: GeminiModelNameValid(name),
		AuditGroup:      cmp.Or(auditGroup, auditDefaultGroup),
		Channels:        []SuggestionChannel{},
		Suggestions:     []BaselineKeySuggestion{},
		Unmatched:       []string{},
	}
	// The rule audit targets are saved with; abilities allow longer names
	// and spaces, so a served name can fail it.
	if name == "" || len(name) > targetNameMaxBytes || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		s.Auditable, s.NotAuditableReason = false, SuggestionNameInvalid
	}
	s.Served = slices.Contains(model.GetEnabledModelsCached(), name)
	existing, err := model.GetFpAuditTargetByPublicName(name)
	if err != nil {
		return s, err
	}
	if existing != nil {
		s.ExistingTarget = &SuggestionTarget{ID: existing.Id, ModelKey: existing.ModelKey, BaselineModelKey: existing.BaselineModelKey,
			Legacy: existing.ModelKey != existing.PublicName && existing.BaselineModelKey == ""}
	}
	account, err := model.GetActiveFpAuditAccount(s.AuditGroup)
	if err != nil {
		return s, err
	}
	s.AuditAccountActive = account != nil

	// The channels behind the name, in routing order, and where their
	// mappings send it.
	var candidates []ChannelCandidate
	if list := CurrentDeps().ChannelCandidates; list != nil {
		listed, err := list(s.AuditGroup, name)
		if err != nil {
			return s, err
		}
		candidates = orderChannelCandidates(listed)
		candidates = candidates[:min(len(candidates), suggestionMaxChannels)]
	}
	if len(candidates) > 0 {
		ids := make([]int, len(candidates))
		for i, c := range candidates {
			ids[i] = c.ID
		}
		rows, err := model.GetChannelsByIds(ids)
		if err != nil {
			return s, err
		}
		channels := make(map[int]*model.Channel, len(rows))
		for _, ch := range rows {
			channels[ch.Id] = ch
		}
		for _, c := range candidates {
			ch, ok := channels[c.ID]
			if !ok {
				continue
			}
			upstream, mappingError := mappedUpstreamModel(ch.GetModelMapping(), name)
			s.Channels = append(s.Channels, SuggestionChannel{ChannelID: ch.Id, ChannelName: ch.Name, UpstreamModel: upstream, MappingError: mappingError})
		}
	}

	// The candidate keys: every upstream model, then the name without its
	// line tag.
	var keys []string
	channelsByKey := map[string]int{}
	for _, ch := range s.Channels {
		if ch.UpstreamModel == "" {
			continue
		}
		if _, seen := channelsByKey[ch.UpstreamModel]; !seen {
			keys = append(keys, ch.UpstreamModel)
		}
		channelsByKey[ch.UpstreamModel]++
	}
	if s.StrippedName != "" && !slices.Contains(keys, s.StrippedName) {
		keys = append(keys, s.StrippedName)
	}

	refs, err := model.ListFpReferences()
	if err != nil {
		return s, err
	}
	refs = slices.DeleteFunc(refs, func(r model.FpReference) bool { return !r.Enabled })
	upstreams := make([]string, len(refs))
	for i := range refs {
		// A profile that cannot be read matches by model key only.
		if profile, err := ReferenceProfileOf(&refs[i]); err == nil {
			upstreams[i] = profile.UpstreamModel
		}
	}
	def, defErr := activeAuditMethod(model.DB)
	byKey := map[string]*BaselineKeySuggestion{}
	var order []string
	for _, key := range keys {
		channels, lineTag := channelsByKey[key], key == s.StrippedName
		// The suggested keys this candidate leads to; its channels count
		// once per key, however many of the key's references it matches
		// (an official and an OpenRouter reference, for example).
		var matched []string
		for i := range refs {
			r, upstream := &refs[i], upstreams[i]
			// An OpenRouter-style vendor/model id may stand on either side.
			if r.ModelKey != key && (upstream == "" || upstream != key && !strings.HasSuffix(upstream, "/"+key)) &&
				!strings.HasSuffix(key, "/"+r.ModelKey) {
				continue
			}
			sug, ok := byKey[r.ModelKey]
			if !ok {
				sug = &BaselineKeySuggestion{BaselineModelKey: r.ModelKey, Evidence: []string{}, References: []SuggestionRef{}}
				byKey[r.ModelKey] = sug
				order = append(order, r.ModelKey)
			}
			if !slices.ContainsFunc(sug.References, func(ref SuggestionRef) bool { return ref.ID == r.Id }) {
				sug.References = append(sug.References, SuggestionRef{ID: r.Id, Role: r.Role, SourceType: r.SourceType, Vendor: r.Vendor, UpstreamModel: upstream})
			}
			if slices.Contains(matched, r.ModelKey) {
				continue
			}
			matched = append(matched, r.ModelKey)
			sug.Channels += channels
			if channels > 0 && !slices.Contains(sug.Evidence, SuggestionEvidenceChannelMapping) {
				sug.Evidence = append(sug.Evidence, SuggestionEvidenceChannelMapping)
			}
			if lineTag && !slices.Contains(sug.Evidence, SuggestionEvidenceLineTag) {
				sug.Evidence = append(sug.Evidence, SuggestionEvidenceLineTag)
			}
		}
		if len(matched) == 0 {
			s.Unmatched = append(s.Unmatched, key)
		}
	}
	for _, key := range order {
		sug := byKey[key]
		baseline, data, err := SelectAuditBaseline(key)
		if err != nil {
			return s, err
		}
		if baseline != nil {
			stale := baseline.Status == model.FpBaselineStatusStale || defErr == nil && !baselineFresh(baseline, now, def.Thresholds)
			sug.Baseline = &SuggestionBaseline{ID: baseline.Id, Status: baseline.Status, Fresh: !stale, SourceType: baseline.SourceType,
				Protocol: string(data.Protocol)}
		}
		sharing, err := targetsSharingBaseline(model.DB, key, true)
		if err != nil {
			return s, err
		}
		sug.SharingTargets = len(sharing)
		s.Suggestions = append(s.Suggestions, *sug)
	}
	// With a baseline first, then by channels, then by key.
	slices.SortStableFunc(s.Suggestions, func(a, b BaselineKeySuggestion) int {
		if (a.Baseline == nil) != (b.Baseline == nil) {
			if a.Baseline != nil {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.Channels, a.Channels), cmp.Compare(a.BaselineModelKey, b.BaselineModelKey))
	})

	if len(s.Suggestions) > 0 && len(s.Suggestions[0].References) > 0 {
		s.SuggestedVendor = s.Suggestions[0].References[0].Vendor
		return s, nil
	}
	s.SuggestedVendor = VendorOf(s.StrippedName)
	return s, nil
}

// mappedUpstreamModel is the model a channel whose model_mapping is
// mapping sends a request for name to, walked as the relay walks it
// (relay/helper/model_mapped.go, ModelMappedHelper): the current name, or
// its reasoning.BaseModelName when it has no entry, is looked up; a missing
// or empty entry ends the walk; a self-mapping at the origin means "not
// mapped" and later ends the walk at that name; any other repeat is a
// cycle. It answers the upstream model, or "" and the reason
// (SuggestionMappingUnreadable, SuggestionMappingCycle) when the relay
// would refuse the request.
func mappedUpstreamModel(mapping, name string) (string, string) {
	if mapping == "" || mapping == "{}" {
		return name, ""
	}
	modelMap := map[string]string{}
	if err := common.UnmarshalJsonStr(mapping, &modelMap); err != nil {
		return "", SuggestionMappingUnreadable
	}
	current := name
	visited := map[string]bool{current: true}
	for {
		mapped, exists := modelMap[current]
		if base := reasoning.BaseModelName(current); (!exists || mapped == "") && base != current {
			mapped, exists = modelMap[base]
		}
		if !exists || mapped == "" {
			return current, ""
		}
		if visited[mapped] {
			if mapped == current {
				return current, ""
			}
			return "", SuggestionMappingCycle
		}
		visited[mapped] = true
		current = mapped
	}
}
