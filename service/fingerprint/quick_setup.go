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
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// One-click setup (POST /quick-setup/propose): from site names, the real
// model each serves, the source to register it from (an existing
// reference, root's official key, else OpenRouter), its id and prices on
// that source, a cheaper same-family discriminator, and what blocks it.
// It writes nothing; the outbound calls (catalog, endpoints, official
// lists) share one 20-second deadline, run four endpoint lookups at a time
// and skip a host after its first transport failure.

const (
	proposeDeadline   = 20 * time.Second
	proposeLookups    = 4
	proposeMaxNames   = 50
	proposeVertexSlug = "google-vertex"
)

// Source reasons, blockers, notes and skip reasons of a proposal.
const (
	SetupSourceExistingReference = "existing_reference"
	SetupSourceOfficialKey       = "official_key"
	SetupSourceNoOfficialKey     = "no_official_key"
	SetupSourceGeminiNamesChat   = "gemini_names_need_chat"
	SetupSourceNoKey             = "no_key"

	SetupBlockerDataKeyMissing     = "data_key_missing"
	SetupBlockerNoKey              = "no_key"
	SetupBlockerCatalogUnavailable = "catalog_unavailable"
	SetupBlockerModelNotFound      = "model_not_found"
	SetupBlockerNotFoundOnSource   = "model_not_found_on_source"
	SetupBlockerProviderMissing    = "provider_missing"
	SetupBlockerPriceUnknown       = "price_unknown"
	SetupBlockerNoDiscriminator    = "discriminator_missing"

	SetupNoteAltProvider    = "alt_provider"
	SetupNoteSharesBaseline = "shares_baseline"
	SetupNoteBaselineFresh  = "baseline_fresh"

	SetupSkipNameInvalid       = "name_invalid"
	SetupSkipVendorUnsupported = "vendor_unsupported"
	SetupSkipDuplicate         = "duplicate"
)

// SetupPrices are list prices per million tokens; Known is false when the
// source gave none.
type SetupPrices struct {
	InputPerM  float64 `json:"input_per_m"`
	OutputPerM float64 `json:"output_per_m"`
	Known      bool    `json:"known"`
}

// SetupReference is the reference a proposal reuses (Exists) or creates.
type SetupReference struct {
	ID        int64  `json:"id"`
	Exists    bool   `json:"exists"`
	KeySource string `json:"key_source"`
}

// SetupDiscriminator is the proposed cheaper same-family model.
type SetupDiscriminator struct {
	ModelKey      string      `json:"model_key"`
	UpstreamModel string      `json:"upstream_model"`
	Prices        SetupPrices `json:"prices"`
	ReferenceID   int64       `json:"reference_id"`
	Exists        bool        `json:"exists"`
	Rule          string      `json:"rule"`
}

// SetupProposal is one real model of the names and how to register it.
type SetupProposal struct {
	ModelKey      string              `json:"model_key"`
	Vendor        string              `json:"vendor"`
	Names         []string            `json:"names"`
	Evidence      []string            `json:"evidence"`
	SourceType    string              `json:"source_type"`
	SourceReason  string              `json:"source_reason"`
	KeyConfigured bool                `json:"key_configured"`
	UpstreamModel string              `json:"upstream_model"`
	ProviderOnly  []string            `json:"provider_only"`
	ProviderOK    *bool               `json:"provider_ok"`
	Prices        SetupPrices         `json:"prices"`
	Reference     SetupReference      `json:"reference"`
	Discriminator *SetupDiscriminator `json:"discriminator"`
	Baseline      *SiteModelBaseline  `json:"baseline"`
	Blockers      []string            `json:"blockers"`
	Notes         []string            `json:"notes"`
}

// SetupSkipped is a name the proposal leaves out.
type SetupSkipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// SetupCatalogState is whether the OpenRouter list was available.
type SetupCatalogState struct {
	Available bool            `json:"available"`
	FetchedAt int64           `json:"fetched_at"`
	Error     *common.Message `json:"error"`
}

// SetupProposals is the answer of propose.
type SetupProposals struct {
	Catalog   SetupCatalogState `json:"catalog"`
	DataKeyOK bool              `json:"data_key_ok"`
	Proposals []SetupProposal   `json:"proposals"`
	Skipped   []SetupSkipped    `json:"skipped"`
}

// errProposeTooMany refuses an empty or oversized list.
var errProposeTooMany = common.NewMessage("Field {{field}} must be between {{min}} and {{max}}",
	map[string]any{"field": "names", "min": 1, "max": proposeMaxNames})

// hostSkip remembers the hosts whose first call of a proposal failed in
// transport, so later lookups to them are skipped.
type hostSkip struct {
	sync.Mutex
	failed map[string]bool
}

func (h *hostSkip) skip(host string) bool {
	h.Lock()
	defer h.Unlock()
	return h.failed[host]
}

func (h *hostSkip) fail(host string, err error) {
	if !errors.Is(err, errTransport) {
		return
	}
	h.Lock()
	h.failed[host] = true
	h.Unlock()
}

// ProposeSetup proposes how to register the real models of names, audited
// in group auditGroup.
func ProposeSetup(ctx context.Context, names []string, auditGroup string) (SetupProposals, error) {
	if len(names) == 0 || len(names) > proposeMaxNames {
		return SetupProposals{}, errProposeTooMany
	}
	ctx, cancel := context.WithTimeout(ctx, proposeDeadline)
	defer cancel()
	group := cmp.Or(strings.TrimSpace(auditGroup), auditDefaultGroup)
	out := SetupProposals{Proposals: []SetupProposal{}, Skipped: []SetupSkipped{}}
	_, keyErr := DataKey()
	out.DataKeyOK = keyErr == nil

	// Group the names by their real model (the channels of every name in
	// one lookup).
	type key struct{ vendor, real string }
	var order []key
	byKey := map[key]*SetupProposal{}
	seen := map[string]bool{}
	var valid []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		if seen[name] {
			out.Skipped = append(out.Skipped, SetupSkipped{name, SetupSkipDuplicate})
			continue
		}
		seen[name] = true
		if !TargetNameValid(name) {
			out.Skipped = append(out.Skipped, SetupSkipped{name, SetupSkipNameInvalid})
			continue
		}
		valid = append(valid, name)
	}
	channels, err := quickCheckChannelsOf(group, valid)
	if err != nil {
		return out, err
	}
	for _, name := range valid {
		real, evidence := RealModelOf(name, channels[name].upstreams)
		vendor := VendorOf(real)
		if vendor == "" {
			out.Skipped = append(out.Skipped, SetupSkipped{name, SetupSkipVendorUnsupported})
			continue
		}
		k := key{vendor, real}
		p := byKey[k]
		if p == nil {
			p = &SetupProposal{ModelKey: real, Vendor: vendor, Names: []string{}, Evidence: []string{}, ProviderOnly: []string{},
				Blockers: []string{}, Notes: []string{}}
			byKey[k] = p
			order = append(order, k)
		}
		p.Names = append(p.Names, name)
		if evidence != "" && !slices.Contains(p.Evidence, evidence) {
			p.Evidence = append(p.Evidence, evidence)
		}
	}
	if len(order) == 0 {
		return out, nil
	}

	refs, err := model.ListFpReferences()
	if err != nil {
		return out, err
	}
	// The vendor keys, read once for every proposal and official list.
	keyRows, err := model.ListFpVendorKeys()
	if err != nil {
		return out, err
	}
	vendorKeys := proposeKeys{stored: map[string]bool{}, rows: map[string]*model.FpVendorKey{}}
	for i := range keyRows {
		vendorKeys.stored[keyRows[i].Source], vendorKeys.rows[keyRows[i].Source] = true, &keyRows[i]
	}
	skip := &hostSkip{failed: map[string]bool{}}
	catalog, fetchedAt, available := Catalog(ctx)
	out.Catalog = SetupCatalogState{Available: available, FetchedAt: fetchedAt}
	if !available {
		out.Catalog.Error = ErrCatalogUnavailable
		skip.failed[openRouterHost] = true
		catalog = nil
	}
	def, defErr := activeAuditMethod(model.DB)
	now := CurrentDeps().Now().Unix()

	var lookups []func()
	for _, k := range order {
		p := byKey[k]
		if !out.DataKeyOK {
			p.Blockers = append(p.Blockers, SetupBlockerDataKeyMissing)
		}
		proposeSource(ctx, p, refs, vendorKeys, catalog, available, skip)
		if p.SourceType == SourceTypeOpenRouter && p.UpstreamModel != "" && p.Reference.ID == 0 {
			lookups = append(lookups, func() { proposeProvider(ctx, p, catalog, skip) })
		}
		proposeDiscriminator(ctx, p, refs, vendorKeys, catalog, available, skip)
	}
	// The audit baseline of every model key, in one read without the
	// baselines' data. Fresh as apply judges it (BaselineFreshNow): only
	// under an active method, so a proposal never says "no registration
	// needed" where apply would plan one.
	keys := make([]string, 0, len(order))
	for _, k := range order {
		keys = append(keys, byKey[k].ModelKey)
	}
	metas, err := model.ListFpBaselinesMetaByKeysTx(model.DB, keys, []string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return out, err
	}
	for _, k := range order {
		p := byKey[k]
		baseline := auditBaseline(slices.DeleteFunc(slices.Clone(metas), func(b model.FpBaseline) bool { return b.ModelKey != p.ModelKey }))
		if baseline == nil {
			continue
		}
		fresh := defErr == nil && baselineFresh(baseline, now, def.Thresholds)
		p.Baseline = &SiteModelBaseline{ID: baseline.Id, Status: baseline.Status, Fresh: fresh}
		if fresh {
			p.Notes = append(p.Notes, SetupNoteBaselineFresh)
		} else {
			p.Notes = append(p.Notes, SetupNoteSharesBaseline)
		}
	}
	// Endpoint lookups, four at a time, within the deadline.
	sem := make(chan struct{}, proposeLookups)
	var wg sync.WaitGroup
	for _, lookup := range lookups {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			lookup()
		})
	}
	wg.Wait()
	for _, k := range order {
		out.Proposals = append(out.Proposals, *byKey[k])
	}
	return out, nil
}

// proposeKeys are root's vendor keys, read once per proposal: the sources
// that have one, and the rows the official lists are read with.
type proposeKeys struct {
	stored map[string]bool
	rows   map[string]*model.FpVendorKey
}

// proposeSource picks the source of p: an enabled reference of the real
// model (official first), else root's official key, else OpenRouter; and
// the source's id and prices.
func proposeSource(ctx context.Context, p *SetupProposal, refs []model.FpReference, keys proposeKeys,
	catalog []CatalogModel, available bool, skip *hostSkip) {
	stored := keys.stored
	if ref := matchingReference(refs, p.ModelKey, model.FpReferenceRoleReference); ref != nil {
		p.ModelKey, p.SourceType, p.SourceReason = ref.ModelKey, ref.SourceType, SetupSourceExistingReference
		p.Reference = SetupReference{ID: ref.Id, Exists: true, KeySource: ReferenceKeySource(ref, stored)}
		p.KeyConfigured = p.Reference.KeySource != "none"
		if profile, err := ReferenceProfileOf(ref); err == nil {
			p.UpstreamModel = profile.UpstreamModel
		}
		if providers, err := ref.GetProviderOnly(); err == nil && providers != nil {
			p.ProviderOnly = providers
		}
		p.Prices = SetupPrices{InputPerM: ref.PriceInputPerM, OutputPerM: ref.PriceOutputPerM,
			Known: ref.PriceInputPerM > 0 && ref.PriceOutputPerM > 0}
		if !p.KeyConfigured {
			p.Blockers = append(p.Blockers, SetupBlockerNoKey)
		}
		return
	}
	geminiChat := p.Vendor == VendorGoogle && slices.ContainsFunc(p.Names, func(n string) bool { return !GeminiModelNameValid(n) })
	switch {
	case stored[p.Vendor] && !geminiChat:
		p.SourceType, p.SourceReason, p.KeyConfigured = SourceTypeOfficial, SetupSourceOfficialKey, true
	case stored[p.Vendor] && geminiChat:
		p.SourceType, p.SourceReason = SourceTypeOpenRouter, SetupSourceGeminiNamesChat
		p.KeyConfigured = stored[model.FpVendorSourceOpenRouter]
	case stored[model.FpVendorSourceOpenRouter]:
		p.SourceType, p.SourceReason, p.KeyConfigured = SourceTypeOpenRouter, SetupSourceNoOfficialKey, true
	default:
		p.SourceType, p.SourceReason = SourceTypeOpenRouter, SetupSourceNoKey
	}
	reference := SetupReference{KeySource: "none"}
	if p.KeyConfigured {
		reference.KeySource = "vendor"
	}
	// A reference of the model and source that is not reused as is (it is
	// disabled or a discriminator) is still the one apply finds; its own
	// key or channel counts as a key.
	if existing := sourceReference(refs, p.ModelKey, p.SourceType); existing != nil {
		reference = SetupReference{ID: existing.Id, Exists: true, KeySource: ReferenceKeySource(existing, stored)}
		p.KeyConfigured = reference.KeySource != "none"
	}
	p.Reference = reference
	if !p.KeyConfigured {
		p.Blockers = append(p.Blockers, SetupBlockerNoKey)
	}
	if p.SourceType == SourceTypeOpenRouter {
		p.ProviderOnly = slices.Clone(DefaultProviderOnly(p.Vendor))
	}

	// The catalog gives the prices (both sources) and the OpenRouter id.
	if !available {
		p.Blockers = append(p.Blockers, SetupBlockerCatalogUnavailable, SetupBlockerPriceUnknown)
	} else if m, ok := MatchCatalogModel(catalog, p.Vendor, p.ModelKey); ok {
		p.Prices = SetupPrices{InputPerM: m.InputPerM, OutputPerM: m.OutputPerM, Known: m.PriceKnown}
		if p.SourceType == SourceTypeOpenRouter {
			p.UpstreamModel = m.ID
		}
		if !m.PriceKnown {
			p.Blockers = append(p.Blockers, SetupBlockerPriceUnknown)
		}
	} else {
		p.Blockers = append(p.Blockers, SetupBlockerModelNotFound)
	}
	// An official source sends its own id.
	if p.SourceType == SourceTypeOfficial {
		host := officialHosts[p.Vendor]
		if skip.skip(host) {
			p.Blockers = append(p.Blockers, SetupBlockerNotFoundOnSource)
			return
		}
		ids, err := OfficialModelIDs(ctx, p.Vendor, keys.rows[p.Vendor])
		if err != nil {
			skip.fail(host, err)
			p.Blockers = append(p.Blockers, SetupBlockerNotFoundOnSource)
			return
		}
		id, ok := matchModel(ids, func(string) int64 { return 0 }, "", p.ModelKey)
		if !ok {
			p.Blockers = append(p.Blockers, SetupBlockerNotFoundOnSource)
			return
		}
		if id != p.ModelKey {
			p.UpstreamModel = id
		}
	}
}

// proposeProvider checks that the pinned first-party provider serves the
// OpenRouter id; for Google, Vertex is proposed when AI Studio does not.
// No reading (provider_ok null) when the lookup fails.
func proposeProvider(ctx context.Context, p *SetupProposal, catalog []CatalogModel, skip *hostSkip) {
	if skip.skip(openRouterHost) || ctx.Err() != nil {
		return
	}
	providers, err := EndpointProviders(ctx, p.UpstreamModel, catalog)
	if err != nil {
		skip.fail(openRouterHost, err)
		return
	}
	ok := len(p.ProviderOnly) > 0 && slices.Contains(providers, p.ProviderOnly[0])
	switch {
	case ok:
	case p.Vendor == VendorGoogle && slices.Contains(providers, proposeVertexSlug):
		p.ProviderOnly, ok = []string{proposeVertexSlug}, true
		p.Notes = append(p.Notes, SetupNoteAltProvider)
	default:
		p.Blockers = append(p.Blockers, SetupBlockerProviderMissing)
	}
	p.ProviderOK = &ok
}

// matchingReference is the enabled reference of role whose model key or
// profile upstream id is real (normalized), official before OpenRouter.
func matchingReference(refs []model.FpReference, real, role string) *model.FpReference {
	var picked *model.FpReference
	for i := range refs {
		r := &refs[i]
		if !r.Enabled || r.Role != role {
			continue
		}
		upstream := ""
		if profile, err := ReferenceProfileOf(r); err == nil {
			upstream = profile.UpstreamModel
		}
		if normalizeRealModel(r.ModelKey) != real && (upstream == "" || normalizeRealModel(upstream) != real) {
			continue
		}
		if picked == nil || picked.SourceType != SourceTypeOfficial && r.SourceType == SourceTypeOfficial {
			picked = r
		}
	}
	return picked
}

// sourceReference is the reference of exactly (modelKey, sourceType) among
// refs, or read from the database when refs is nil.
func sourceReference(refs []model.FpReference, modelKey, sourceType string) *model.FpReference {
	if refs == nil {
		ref, err := model.GetFpReferenceByModelSource(modelKey, sourceType)
		if err != nil {
			return nil
		}
		return ref
	}
	for i := range refs {
		if refs[i].ModelKey == modelKey && refs[i].SourceType == sourceType {
			return &refs[i]
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Discriminator rules
// ---------------------------------------------------------------------------

var (
	geminiVersioned = regexp.MustCompile(`^gemini-(\d+(?:\.\d+)?)-(pro|flash-lite|flash)(.*)$`)
	claudeVersioned = regexp.MustCompile(`^claude-(opus|sonnet|haiku|fable)-(\d+(?:\.\d+)?)(.*)$`)
	gptVersioned    = regexp.MustCompile(`^gpt-(\d+(?:\.\d+)?)(?:-(mini|nano))?$`)
)

// discriminatorCandidate is one proposed discriminator with its rule.
type discriminatorCandidate struct {
	rule string
	ids  []string // real-model ids in order ("" when a rule matched nothing)
}

// bareIDs are the catalog ids of vendor without the vendor prefix, with
// their models.
func bareIDs(catalog []CatalogModel, vendor string) map[string]CatalogModel {
	out := map[string]CatalogModel{}
	for _, m := range catalog {
		if m.Vendor != vendor {
			continue
		}
		if _, bare, ok := strings.Cut(m.ID, "/"); ok {
			out[NormalizeModelID(bare)] = m
		}
	}
	return out
}

func versionOf(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

// newestMatching is the bare catalog ids matching re (excluding exclude),
// newest first.
func newestMatching(ids map[string]CatalogModel, re *regexp.Regexp, keep func(m []string) bool, exclude string) []string {
	var out []string
	for id := range ids {
		if id == exclude {
			continue
		}
		if m := re.FindStringSubmatch(id); m != nil && (keep == nil || keep(m)) {
			out = append(out, id)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(cmp.Compare(ids[b].Created, ids[a].Created), cmp.Compare(a, b)) })
	return out
}

// discriminatorCandidates are the rule candidates of claim (normalized),
// in rule order (§5.4); without a catalog the newest-style rules give
// nothing.
func discriminatorCandidates(claim string, ids map[string]CatalogModel) []discriminatorCandidate {
	var out []discriminatorCandidate
	if m := geminiVersioned.FindStringSubmatch(claim); m != nil {
		version := m[1]
		switch m[2] {
		case "pro":
			out = append(out, discriminatorCandidate{"pro_to_flash", []string{"gemini-" + version + "-flash", "gemini-" + version + "-flash-lite"}})
		case "flash":
			if m[3] == "" {
				lite := []string{"gemini-" + version + "-flash-lite"}
				lite = append(lite, newestMatching(ids, regexp.MustCompile(`^gemini-[\d.]+-flash-lite$`), nil, lite[0])...)
				out = append(out, discriminatorCandidate{"flash_to_flash_lite", lite})
			}
		case "flash-lite":
			older := newestMatching(ids, regexp.MustCompile(`^gemini-([\d.]+)-flash-lite$`), func(g []string) bool {
				return versionOf(g[1]) < versionOf(version)
			}, claim)
			out = append(out, discriminatorCandidate{"flash_lite_to_older", older})
		}
	}
	if m := claudeVersioned.FindStringSubmatch(claim); m != nil {
		version := m[2]
		switch m[1] {
		case "opus":
			sonnets := []string{"claude-sonnet-" + version}
			sonnets = append(sonnets, newestMatching(ids, regexp.MustCompile(`^claude-sonnet-[\d.]+$`), nil, sonnets[0])...)
			out = append(out, discriminatorCandidate{"opus_to_sonnet", sonnets})
		case "sonnet":
			out = append(out, discriminatorCandidate{"sonnet_to_haiku", newestMatching(ids, regexp.MustCompile(`^claude-haiku-[\d.]+$`), nil, "")})
		case "haiku":
			out = append(out, discriminatorCandidate{"haiku_to_older", newestMatching(ids, regexp.MustCompile(`^claude-haiku-([\d.]+)$`),
				func(g []string) bool { return versionOf(g[1]) < versionOf(version) }, claim)})
		}
	}
	if m := gptVersioned.FindStringSubmatch(claim); m != nil {
		switch m[2] {
		case "":
			out = append(out, discriminatorCandidate{"gpt_to_mini", []string{"gpt-" + m[1] + "-mini", "gpt-" + m[1] + "-nano"}})
		case "mini":
			out = append(out, discriminatorCandidate{"mini_to_nano", []string{"gpt-" + m[1] + "-nano"}})
		}
	}
	return out
}

// cheaperSameVendor is the vendor's catalog id cheaper than the claim with
// the longest common prefix; a tie goes to the more expensive (the closest
// substitute).
func cheaperSameVendor(claim string, claimCost float64, ids map[string]CatalogModel) string {
	best, bestPrefix, bestCost := "", -1, -1.0
	for id, m := range ids {
		cost := m.InputPerM + m.OutputPerM
		if id == claim || !m.PriceKnown || cost >= claimCost {
			continue
		}
		prefix := 0
		for prefix < len(id) && prefix < len(claim) && id[prefix] == claim[prefix] {
			prefix++
		}
		if prefix > bestPrefix || prefix == bestPrefix && (cost > bestCost || cost == bestCost && id < best) {
			best, bestPrefix, bestCost = id, prefix, cost
		}
	}
	return best
}

// proposeDiscriminator picks p's discriminator: the existing reference's
// first one, else the first rule candidate the catalog has (same vendor,
// cheaper than the claim), else the cheaper same-vendor model with the
// longest common id; without a catalog only the first candidate's name,
// with price_unknown.
func proposeDiscriminator(ctx context.Context, p *SetupProposal, refs []model.FpReference, keys proposeKeys, catalog []CatalogModel,
	available bool, skip *hostSkip) {
	if p.Reference.Exists {
		if ref := findReference(refs, p.Reference.ID); ref != nil {
			if ids, err := ref.GetDiscriminatorIDs(); err == nil && len(ids) > 0 {
				if disc := findReference(refs, ids[0]); disc != nil {
					d := &SetupDiscriminator{ModelKey: disc.ModelKey, ReferenceID: disc.Id, Exists: true, Rule: SetupSourceExistingReference,
						Prices: SetupPrices{InputPerM: disc.PriceInputPerM, OutputPerM: disc.PriceOutputPerM, Known: disc.PriceInputPerM > 0 && disc.PriceOutputPerM > 0}}
					if profile, err := ReferenceProfileOf(disc); err == nil {
						d.UpstreamModel = profile.UpstreamModel
					}
					p.Discriminator = d
					return
				}
			}
		}
	}
	claim := NormalizeModelID(p.ModelKey)
	ids := bareIDs(catalog, p.Vendor)
	rules := discriminatorCandidates(claim, ids)
	if !available {
		for _, rule := range rules {
			if len(rule.ids) > 0 {
				p.Discriminator = &SetupDiscriminator{ModelKey: rule.ids[0], Rule: rule.rule}
				p.Blockers = appendOnce(p.Blockers, SetupBlockerPriceUnknown)
				return
			}
		}
		p.Blockers = appendOnce(p.Blockers, SetupBlockerNoDiscriminator)
		return
	}
	claimCost := p.Prices.InputPerM + p.Prices.OutputPerM
	pick := func(rule, id string) bool {
		m, ok := ids[NormalizeModelID(id)]
		if !ok || !m.PriceKnown || claimCost > 0 && m.InputPerM+m.OutputPerM >= claimCost {
			return false
		}
		d := &SetupDiscriminator{ModelKey: NormalizeModelID(id), Rule: rule,
			Prices: SetupPrices{InputPerM: m.InputPerM, OutputPerM: m.OutputPerM, Known: true}}
		switch p.SourceType {
		case SourceTypeOpenRouter:
			d.UpstreamModel = m.ID
		case SourceTypeOfficial:
			// The official list was read (and cached) for the claim.
			if skip.skip(officialHosts[p.Vendor]) {
				return false
			}
			official, err := OfficialModelIDs(ctx, p.Vendor, keys.rows[p.Vendor])
			if err != nil {
				return false
			}
			upstream, ok := matchModel(official, func(string) int64 { return 0 }, "", d.ModelKey)
			if !ok {
				return false
			}
			if upstream != d.ModelKey {
				d.UpstreamModel = upstream
			}
		}
		if existing := sourceReference(refs, d.ModelKey, p.SourceType); existing != nil {
			d.ReferenceID, d.Exists = existing.Id, true
		}
		p.Discriminator = d
		return true
	}
	for _, rule := range rules {
		for _, id := range rule.ids {
			if pick(rule.rule, id) {
				return
			}
		}
	}
	if claimCost > 0 {
		if id := cheaperSameVendor(claim, claimCost, ids); id != "" && pick("cheaper_same_vendor", id) {
			return
		}
	}
	p.Blockers = appendOnce(p.Blockers, SetupBlockerNoDiscriminator)
}

func findReference(refs []model.FpReference, id int64) *model.FpReference {
	for i := range refs {
		if refs[i].Id == id {
			return &refs[i]
		}
	}
	return nil
}

func appendOnce(list []string, value string) []string {
	if slices.Contains(list, value) {
		return list
	}
	return append(list, value)
}
