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
	"slices"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/quickcheck"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// The site's own model names (GET /site-models): what users of a group can
// call, grouped by the real model each name most likely serves, with the
// channels behind each name and whether a target already uses it. Read from
// the memory channel cache when it is on, else in one statement per 500
// names; cached per group for 60 seconds.

const (
	// siteModelsTTL is how long a group's list is cached.
	siteModelsTTL int64 = 60
	// siteModelsMaxNames bounds the names of one answer (Total counts all).
	siteModelsMaxNames = 5000
	// siteModelsMaxChannels is how many channels a name lists.
	siteModelsMaxChannels = 5
)

// SiteModelList is the answer of GET /site-models.
type SiteModelList struct {
	AuditGroup string           `json:"audit_group"`
	Total      int              `json:"total"`
	BuiltAt    int64            `json:"built_at"`
	Groups     []SiteModelGroup `json:"groups"`
	// ChannelNames names every channel the names list, once.
	ChannelNames     map[int]string `json:"channel_names"`
	PublicLogEnabled bool           `json:"public_log_enabled"`
}

// SiteModelGroup is the names of one detected real model ("" for names
// whose real model is unknown), with the baseline and references that
// would audit them.
type SiteModelGroup struct {
	RealModel    string             `json:"real_model"`
	Vendor       string             `json:"vendor"`
	Baseline     *SiteModelBaseline `json:"baseline"`
	ReferenceIDs []int64            `json:"reference_ids"`
	Names        []SiteModelName    `json:"names"`
}

// SiteModelBaseline is the audit baseline of a real model.
type SiteModelBaseline struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	Fresh  bool   `json:"fresh"`
}

// SiteModelName is one site model name.
type SiteModelName struct {
	Name               string             `json:"name"`
	Auditable          bool               `json:"auditable"`
	NotAuditableReason string             `json:"not_auditable_reason"`
	Evidence           string             `json:"evidence"`
	ChannelCount       int                `json:"channel_count"`
	Channels           []SiteModelChannel `json:"channels"`
	Restricted         bool               `json:"restricted"`
	Target             *SiteModelTarget   `json:"target"`
	// QuickSupported: a quick check can read the name's own claim;
	// QuickAlias: the name says no model (no family the engine reads and no
	// vendor the vendor rules name), so a quick check cannot vouch for it.
	QuickSupported bool `json:"quick_supported"`
	QuickAlias     bool `json:"quick_alias"`
}

// SiteModelChannel is a channel behind a name and the upstream model its
// mapping sends.
type SiteModelChannel struct {
	ID            int    `json:"id"`
	UpstreamModel string `json:"upstream_model"`
	MappingError  string `json:"mapping_error"`
}

// SiteModelTarget is the audit target that uses a name.
type SiteModelTarget struct {
	ID            int64 `json:"id"`
	Enabled       bool  `json:"enabled"`
	PendingEnable bool  `json:"pending_enable"`
	QuickCheck    bool  `json:"quick_check"`
}

// siteModelsCache holds SiteModelList by audit group.
var siteModelsCache sync.Map // string -> SiteModelList

// TargetNameValid reports whether name passes the audit target name rule:
// 1 to 128 bytes without spaces or control characters.
func TargetNameValid(name string) bool {
	return name != "" && len(name) <= targetNameMaxBytes &&
		!strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

// siteNameChannels is the channels behind each name for the groups, in
// routing order: from the memory channel cache, else from the abilities.
func siteNameChannels(groups, names []string) (map[string][]*model.Channel, error) {
	ids := map[string][]int{}
	memory := true
	for _, group := range groups {
		for _, name := range names {
			list, ok := model.CacheGetGroupModelChannelIDs(group, name)
			if !ok {
				memory = false
				break
			}
			ids[name] = append(ids[name], list...)
		}
		if !memory {
			break
		}
	}
	if !memory {
		ids = map[string][]int{}
		for start := 0; start < len(names); start += 500 {
			var abilities []model.Ability
			if err := model.DB.Select("model", "channel_id").
				Where(map[string]any{"group": groups, "model": names[start:min(start+500, len(names))], "enabled": true}).
				Find(&abilities).Error; err != nil {
				return nil, err
			}
			for _, a := range abilities {
				ids[a.Model] = append(ids[a.Model], a.ChannelId)
			}
		}
	}
	var all []int
	for _, list := range ids {
		all = append(all, list...)
	}
	slices.Sort(all)
	all = slices.Compact(all)
	snapshot := &consoleSnapshot{channels: map[int]*model.Channel{}}
	if err := snapshot.loadChannels(all); err != nil {
		return nil, err
	}
	out := make(map[string][]*model.Channel, len(ids))
	for name, list := range ids {
		var candidates []ChannelCandidate
		for _, id := range list {
			ch := snapshot.channels[id]
			if ch == nil || ch.Status != common.ChannelStatusEnabled || slices.Contains(ch.GetGroups(), ReferenceGroup) {
				continue
			}
			candidate := ChannelCandidate{ID: id, Type: ch.Type, Priority: int(ch.GetPriority())}
			if ch.Weight != nil {
				candidate.Weight = *ch.Weight
			}
			candidates = append(candidates, candidate)
		}
		for _, c := range orderChannelCandidates(candidates) {
			out[name] = append(out[name], snapshot.channels[c.ID])
		}
	}
	return out, nil
}

// SiteModels lists the site's enabled model names that users of
// auditGroup ("" for default) can call, grouped by detected real model, at
// now. q filters the names by a case-insensitive substring before the
// 5000-name cap; fresh bypasses the 60-second cache.
func SiteModels(auditGroup, q string, now int64, fresh bool) (SiteModelList, error) {
	group := cmp.Or(auditGroup, auditDefaultGroup)
	var full SiteModelList
	cached, ok := siteModelsCache.Load(group)
	if ok && !fresh {
		full = cached.(SiteModelList)
		ok = now >= full.BuiltAt && now-full.BuiltAt < siteModelsTTL
	}
	if !ok || fresh {
		built, err := buildSiteModels(group, now)
		if err != nil {
			return SiteModelList{}, err
		}
		siteModelsCache.Store(group, built)
		full = built
	}
	return filterSiteModels(full, q), nil
}

// filterSiteModels is list with only the names containing q (any case),
// at most siteModelsMaxNames, and only the channel names they list.
func filterSiteModels(list SiteModelList, q string) SiteModelList {
	q = strings.ToLower(strings.TrimSpace(q))
	out := list
	out.Groups = []SiteModelGroup{}
	out.ChannelNames = map[int]string{}
	kept := 0
	for _, g := range list.Groups {
		group := g
		group.Names = []SiteModelName{}
		for _, n := range g.Names {
			if q != "" && !strings.Contains(strings.ToLower(n.Name), q) {
				continue
			}
			if kept >= siteModelsMaxNames {
				break
			}
			kept++
			group.Names = append(group.Names, n)
			for _, ch := range n.Channels {
				out.ChannelNames[ch.ID] = list.ChannelNames[ch.ID]
			}
		}
		if len(group.Names) > 0 {
			out.Groups = append(out.Groups, group)
		}
	}
	return out
}

// buildSiteModels reads the whole list of group.
func buildSiteModels(group string, now int64) (SiteModelList, error) {
	s := operation_setting.GetFingerprintSetting()
	list := SiteModelList{AuditGroup: group, BuiltAt: now, Groups: []SiteModelGroup{}, ChannelNames: map[int]string{},
		PublicLogEnabled: s.PublicLogEnabled}
	groups := CurrentDeps().usableGroups(group)
	var names []string
	for _, g := range groups {
		names = append(names, model.GetGroupEnabledModelsCached(g)...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	list.Total = len(names)
	if len(names) == 0 {
		return list, nil
	}
	channels, err := siteNameChannels(groups, names)
	if err != nil {
		return list, err
	}

	// The targets by public name (one statement for all targets).
	targets, err := model.ListFpAuditTargets(false)
	if err != nil {
		return list, err
	}
	byName := make(map[string]*model.FpAuditTarget, len(targets))
	for i := range targets {
		byName[targets[i].PublicName] = &targets[i]
	}

	// The enabled references, matched to a real model as SuggestTarget
	// matches a key: by model key or by profile upstream id.
	refs, err := model.ListFpReferences()
	if err != nil {
		return list, err
	}
	refs = slices.DeleteFunc(refs, func(r model.FpReference) bool {
		return !r.Enabled || r.Role != model.FpReferenceRoleReference
	})

	var restricted map[string]bool
	if s.PublicLogEnabled {
		var all []string
		for usable := range usableGroupsForLog() {
			all = append(all, usable)
		}
		missing, err := model.ListFpModelsNotServedByEveryGroup(names, all)
		if err != nil {
			return list, err
		}
		restricted = map[string]bool{}
		for _, name := range missing {
			restricted[name] = true
		}
	}

	byReal := map[string]*SiteModelGroup{}
	var order []string
	for _, name := range names {
		entry := SiteModelName{Name: name, Auditable: true, Channels: []SiteModelChannel{}, Restricted: restricted[name]}
		nameReal, _ := RealModelOf(name, nil)
		nameClaim := quickcheck.NewClaim(nameReal)
		entry.QuickSupported, entry.QuickAlias = nameClaim.Supported(), quickNameKindOf(nameReal) == quickNameAlias
		if !TargetNameValid(name) {
			entry.Auditable, entry.NotAuditableReason = false, SuggestionNameInvalid
		}
		var upstreams []string
		for i, ch := range channels[name] {
			upstream, mappingError := mappedUpstreamModel(ch.GetModelMapping(), name)
			upstreams = append(upstreams, upstream)
			if i < siteModelsMaxChannels {
				entry.Channels = append(entry.Channels, SiteModelChannel{ID: ch.Id, UpstreamModel: upstream, MappingError: mappingError})
				list.ChannelNames[ch.Id] = ch.Name
			}
		}
		entry.ChannelCount = len(channels[name])
		real, evidence := RealModelOf(name, upstreams)
		if VendorOf(real) == "" && evidence != SuggestionEvidenceChannelMapping {
			real = ""
		}
		entry.Evidence = evidence
		if t := byName[name]; t != nil {
			entry.Target = &SiteModelTarget{ID: t.Id, Enabled: t.Enabled, PendingEnable: t.PendingEnable, QuickCheck: t.QuickCheck}
		}
		g := byReal[real]
		if g == nil {
			g = &SiteModelGroup{RealModel: real, Vendor: VendorOf(real), ReferenceIDs: []int64{}, Names: []SiteModelName{}}
			byReal[real] = g
			order = append(order, real)
		}
		g.Names = append(g.Names, entry)
	}

	// The references and baseline of each real model.
	keyOf := map[string]string{}
	var keys []string
	for _, real := range order {
		if real == "" {
			continue
		}
		g := byReal[real]
		for i := range refs {
			r := &refs[i]
			upstream := ""
			if profile, err := ReferenceProfileOf(r); err == nil {
				upstream = profile.UpstreamModel
			}
			if normalizeRealModel(r.ModelKey) != real && (upstream == "" || normalizeRealModel(upstream) != real) {
				continue
			}
			g.ReferenceIDs = append(g.ReferenceIDs, r.Id)
			if keyOf[real] == "" {
				keyOf[real] = r.ModelKey
			}
		}
		key := cmp.Or(keyOf[real], real)
		keyOf[real] = key
		keys = append(keys, key)
	}
	if len(keys) > 0 {
		metas, err := model.ListFpBaselinesMetaByKeysTx(model.DB, keys, []string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
		if err != nil {
			return list, err
		}
		def, defErr := activeAuditMethod(model.DB)
		byKey := map[string][]model.FpBaseline{}
		for _, b := range metas {
			byKey[b.ModelKey] = append(byKey[b.ModelKey], b)
		}
		for _, real := range order {
			if real == "" {
				continue
			}
			if b := auditBaseline(byKey[keyOf[real]]); b != nil {
				stale := b.Status == model.FpBaselineStatusStale || defErr == nil && !baselineFresh(b, now, def.Thresholds)
				byReal[real].Baseline = &SiteModelBaseline{ID: b.Id, Status: b.Status, Fresh: !stale}
			}
		}
	}

	for _, real := range order {
		list.Groups = append(list.Groups, *byReal[real])
	}
	// With a baseline first, then by name count, then by key; the names
	// whose real model is unknown last.
	slices.SortStableFunc(list.Groups, func(a, b SiteModelGroup) int {
		if (a.RealModel == "") != (b.RealModel == "") {
			if a.RealModel == "" {
				return 1
			}
			return -1
		}
		if (a.Baseline == nil) != (b.Baseline == nil) {
			if a.Baseline != nil {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(len(b.Names), len(a.Names)), cmp.Compare(a.RealModel, b.RealModel))
	})
	return list, nil
}

// usableGroupsForLog are the user groups but "auto", which routes through
// the others and serves nothing (the overview's restricted-names rule).
func usableGroupsForLog() map[string]bool {
	groups := map[string]bool{}
	for group := range setting.GetUserUsableGroupsCopy() {
		if group != "auto" {
			groups[group] = true
		}
	}
	return groups
}
