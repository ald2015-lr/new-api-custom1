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
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/quickcheck"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// Values of PublicModelSummary.State besides the model states of judge.
const (
	// PublicStateNotAudited: the target has no public state yet.
	PublicStateNotAudited = "not_audited"
	// PublicStateRelay: the target is marked relay and has no quick result,
	// so no state is sent to users.
	PublicStateRelay = "relay"
)

// Values of PublicModelSummary.Basis: which check the state comes from.
const (
	PublicBasisDeep  = "deep"
	PublicBasisQuick = "quick"
)

// Values of PublicModelSummary.ChannelChecks7d.
const (
	ChannelChecksNone         = "none"
	ChannelChecksNoDifference = "no_difference"
	ChannelChecksDifference   = "difference_found"
	ChannelChecksInconclusive = "inconclusive"
)

// Values of PublicModelSummary.Vendor (the family of the name's own claim).
const (
	PublicVendorClaude   = "claude"
	PublicVendorGPT      = "gpt"
	PublicVendorGemini   = "gemini"
	PublicVendorDeepSeek = "deepseek"
	PublicVendorQwen     = "qwen"
	PublicVendorGLM      = "glm"
	PublicVendorOther    = "other"
)

const (
	// publicSummariesTTL is how long, in seconds, a node serves its built
	// list before it rebuilds it (in the background, serving the old one
	// while it is younger than publicSummariesMaxStale; an older one is
	// never served unless the rebuild fails).
	publicSummariesTTL      = 60
	publicSummariesMaxStale = 2 * publicSummariesTTL
	// publicSummaryWindowDays is the window of the deep audit counts, the
	// alarm and channel check counts.
	publicSummaryWindowDays = 7
)

// PublicModelSummary is what a signed-in user may read about one listed
// site name: its public state, the check it comes from and plain counts. It
// names no channel, cost, batch, key, group, baseline, model key, mapped or
// detected model, or scheduled time.
type PublicModelSummary struct {
	Name           string `json:"name"`             // target public_name
	Vendor         string `json:"vendor"`           // claude | gpt | gemini | deepseek | qwen | glm | other
	Relay          bool   `json:"relay"`            // the target is marked relay
	Deep           bool   `json:"deep"`             // deep comparison is on
	Paused         bool   `json:"paused"`           // listed only through a live accusation: no check is on
	State          string `json:"state"`            // consistent | inconsistent | pending_review | insufficient | not_audited | relay
	Reason         string `json:"reason"`           // deep or quick reason code; "" for not_audited and relay
	Basis          string `json:"basis"`            // deep | quick | ""
	LastCheckedDay string `json:"last_checked_day"` // UTC YYYY-MM-DD of the newest check of the basis; ""
	EventDay       string `json:"event_day"`        // pending: first unconfirmed finding / review start; inconsistent: episode start; ""
	ClearPasses    int    `json:"clear_passes"`     // inconsistent: passes that clear it; else 0
	AuditsInWindow int    `json:"audits_in_window"` // deep: Runs7d; quick: readings in the freshness window
	PassesInWindow int    `json:"passes_in_window"` // deep: Pass7d; quick: consistent readings in the window
	WindowDays     int    `json:"window_days"`      // 7 deep, quick_check_fresh_days quick, 0 otherwise
	RecordIndex    int64  `json:"record_index"`     // log index of the current deep state (public log only); -1
	// ReferenceSource and IndistinguishableFrom are set for the deep basis
	// only; LiveAlerts7d and ChannelChecks7d for deep-on names only.
	ReferenceSource       string   `json:"reference_source"`       // official | openrouter | ""
	IndistinguishableFrom []string `json:"indistinguishable_from"` // reference model keys from the deep notes; []
	LiveAlerts7d          int      `json:"live_alerts_7d"`         // passive alarms of the last 7 days
	ChannelChecks7d       string   `json:"channel_checks_7d"`      // none | no_difference | difference_found | inconclusive
	// TargetId and AuditGroup are never sent: the console joins its rows by
	// the target, and the handler keeps a user's item only when the user can
	// call the name through the audit group.
	TargetId   int64  `json:"-"`
	AuditGroup string `json:"-"`
}

// PublicModelList is the shared list of the user page, built per node.
type PublicModelList struct {
	GeneratedAt int64 `json:"generated_at"`
	FreshDays   int   `json:"fresh_days"`
	// PublicLog: the transparency log is public and initialised (record links
	// and log addresses work); LogAnchored: it has a confirmed Rekor and a
	// confirmed OpenTimestamps anchor.
	PublicLog   bool                 `json:"public_log"`
	LogAnchored bool                 `json:"log_anchored"`
	Items       []PublicModelSummary `json:"items"`
}

// decidedRank orders the decided states: inconsistent over pending review
// over consistent; anything else is undecided (0).
func decidedRank(state string) int {
	switch state {
	case judge.StateInconsistent:
		return 3
	case judge.StatePendingReview:
		return 2
	case judge.StateConsistent:
		return 1
	}
	return 0
}

// publicStateOf is the public state of target t from its deep status (nil
// when none) and its quick state, and whether it is listed. The worst
// decided state wins, a tie goes to deep; a shown deep anomaly that waits
// for its confirmation beats a quick pass (an unhandled REJECT forbids
// consistent); undecided, deep is shown before quick, and quick only while
// the name's quick checks are on. Deep counts only while
// deep comparison is on, except a deep mismatch, which stays (sticky); a
// relay name's deep state is never shown. A name is listed while a check is
// on, or while it is accused publicly (switching the checks off never hides
// a live accusation; deleting the target does).
func publicStateOf(t *model.FpAuditTarget, deep *model.FpModelStatus, quick quickState, clearDeep int, publicLog bool) (PublicModelSummary, bool) {
	item := PublicModelSummary{Name: t.PublicName, Relay: t.Relay, Deep: t.Enabled, State: PublicStateNotAudited, RecordIndex: model.FpLogIndexNone,
		IndistinguishableFrom: []string{}, ChannelChecks7d: ChannelChecksNone, TargetId: t.Id, AuditGroup: auditGroup(t)}
	deepShown := !t.Relay && deep != nil && deep.State != "" && (t.Enabled || deep.State == judge.StateInconsistent)
	deepRank, quickRank := 0, decidedRank(quick.State)
	if deepShown {
		deepRank = decidedRank(deep.State)
	}
	basis := ""
	switch {
	case deepShown && deep.State == judge.StateInsufficient && deep.Reason == model.FpModelStatusReasonReviewUnconfirmed && quick.State == judge.StateConsistent:
		basis = PublicBasisDeep
	case max(deepRank, quickRank) > 0:
		basis = PublicBasisQuick
		if deepRank >= quickRank {
			basis = PublicBasisDeep
		}
	case deepShown:
		basis = PublicBasisDeep
	case quick.State != "" && t.QuickCheck:
		// An undecided quick state (out of date, inconclusive, unsupported,
		// an alias name) speaks only while the name's quick checks are on.
		basis = PublicBasisQuick
	case t.Relay && !t.QuickCheck:
		item.State = PublicStateRelay
	}
	item.Basis = basis
	switch basis {
	case PublicBasisDeep:
		item.State, item.Reason, item.ReferenceSource = deep.State, deep.Reason, deep.BaselineSource
		item.AuditsInWindow, item.PassesInWindow, item.WindowDays = deep.Runs7d, deep.Pass7d, publicSummaryWindowDays
		item.LastCheckedDay = utcDay(deep.LastRunAt)
		switch deep.State {
		case judge.StatePendingReview:
			item.EventDay = utcDay(deep.ReviewSince)
		case judge.StateInconsistent:
			item.EventDay, item.ClearPasses = utcDay(deep.Since), clearDeep
		}
		if publicLog && deep.StateLogIndex >= 0 {
			item.RecordIndex = deep.StateLogIndex
		}
		// Only this member of the admin notes is read.
		var notes struct {
			IndistinguishableFrom []string `json:"indistinguishable_from"`
		}
		if deep.Notes != "" && common.UnmarshalJsonStr(deep.Notes, &notes) == nil && notes.IndistinguishableFrom != nil {
			item.IndistinguishableFrom = notes.IndistinguishableFrom
		}
	case PublicBasisQuick:
		item.State, item.Reason, item.EventDay, item.ClearPasses = quick.State, quick.Reason, quick.EventDay, quick.ClearPasses
		item.AuditsInWindow, item.PassesInWindow, item.WindowDays = quick.Audits, quick.Passes, quick.WindowDays
		item.LastCheckedDay = quick.LastCheckedDay
	}
	accused := quick.State == judge.StatePendingReview || quick.State == judge.StateInconsistent ||
		deepShown && deep.State == judge.StateInconsistent
	listed := t.QuickCheck || t.Enabled || accused
	item.Paused = listed && !t.QuickCheck && !t.Enabled
	return item, listed
}

// publicVendorOf is the vendor bucket of a name's own claim.
func publicVendorOf(claim quickcheck.Claim) string {
	switch claim.Family {
	case quickcheck.FamilyAnthropic:
		return PublicVendorClaude
	case quickcheck.FamilyOpenAI:
		return PublicVendorGPT
	case quickcheck.FamilyGoogle:
		return PublicVendorGemini
	case PublicVendorDeepSeek, PublicVendorQwen, PublicVendorGLM:
		return claim.Family
	}
	return PublicVendorOther
}

// publicRank is the problem-first rank of a public state (the user page,
// its counters and the console sort by it): mismatches, reviews,
// insufficient evidence, passes, out of date, not tested, unverifiable,
// relay lines, then anything unknown.
func publicRank(state, reason string) int {
	switch state {
	case judge.StateInconsistent:
		return 0
	case judge.StatePendingReview:
		return 1
	case judge.StateConsistent:
		return 3
	case PublicStateNotAudited:
		return 5
	case PublicStateRelay:
		return 7
	case judge.StateInsufficient:
		switch reason {
		case QuickReasonStale:
			return 4
		case QuickReasonUnsupported, QuickReasonAlias:
			return 6
		}
		return 2
	}
	return 8
}

// sortPublicItems orders items problem first, then by lower-case name.
func sortPublicItems(items []PublicModelSummary) {
	slices.SortStableFunc(items, func(a, b PublicModelSummary) int {
		if ra, rb := publicRank(a.State, a.Reason), publicRank(b.State, b.Reason); ra != rb {
			return ra - rb
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}

// buildPublicModelList builds the list at now. Its statement count does not
// depend on the number of names: the targets, the e2e statuses, the quick
// histories (two statements, plus one per 500 names whose mismatch is older
// than the window), the active method, the log state and anchors (only while
// the log is public), and the alarm counts and channel runs of the deep-on
// names (one each per 500).
func buildPublicModelList(now int64) (PublicModelList, error) {
	s := operation_setting.GetFingerprintSetting()
	list := PublicModelList{GeneratedAt: now, FreshDays: s.QuickCheckFreshDays, Items: []PublicModelSummary{}}
	targets, err := model.ListFpAuditTargets(false)
	if err != nil {
		return list, err
	}
	statuses, err := model.ListFpModelStatusesE2EPublic()
	if err != nil {
		return list, err
	}
	byModel := make(map[string]*model.FpModelStatus, len(statuses))
	for i := range statuses {
		byModel[statuses[i].ModelKey] = &statuses[i]
	}
	histories, err := quickHistories(now, targets, s)
	if err != nil {
		return list, err
	}
	clearDeep := judge.DefaultThresholds().InconsistentClearPasses
	method, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return list, err
	}
	if method != nil {
		if def, err := LoadMethodDefinition(method); err == nil && def.Thresholds.InconsistentClearPasses >= 1 {
			clearDeep = def.Thresholds.InconsistentClearPasses
		}
	}
	if s.Enabled && s.PublicLogEnabled {
		if list.PublicLog, err = LogInitialized(); err != nil {
			return list, err
		}
	}
	if list.PublicLog {
		rekor, err := model.GetLatestConfirmedFpAnchor(model.FpAnchorKindRekor)
		if err != nil {
			return list, err
		}
		ots, err := model.GetLatestConfirmedFpAnchor(model.FpAnchorKindOTS)
		if err != nil {
			return list, err
		}
		list.LogAnchored = rekor != nil && ots != nil
	}

	deepItems := map[string]int{}
	var deepKeys []string
	for i := range targets {
		t := &targets[i]
		h := histories[t.PublicName]
		item, listed := publicStateOf(t, byModel[t.ModelKey], h.state, clearDeep, list.PublicLog)
		if !listed {
			continue
		}
		item.Vendor = publicVendorOf(quickcheck.NewClaim(h.nameReal))
		if t.Enabled {
			deepItems[t.ModelKey] = len(list.Items)
			deepKeys = append(deepKeys, t.ModelKey)
		}
		list.Items = append(list.Items, item)
	}
	since := now - publicSummaryWindowDays*secondsPerDay
	alarms, err := model.CountFpPassiveAlarmsSinceByKeys(deepKeys, since)
	if err != nil {
		return list, err
	}
	runs, err := model.ListFpChannelRunResultsSinceByKeysTx(model.DB, deepKeys, since)
	if err != nil {
		return list, err
	}
	// Any REJECT in the window is a difference, else any PASS none; a newer
	// pending or cancelled run never hides it. Keys compare exactly here.
	results := map[string]map[string]bool{}
	for _, r := range runs {
		if _, ok := deepItems[r.ModelKey]; !ok {
			continue
		}
		if results[r.ModelKey] == nil {
			results[r.ModelKey] = map[string]bool{}
		}
		results[r.ModelKey][r.Result] = true
	}
	for key, i := range deepItems {
		item := &list.Items[i]
		item.LiveAlerts7d = alarms[key]
		switch seen := results[key]; {
		case len(seen) == 0:
			item.ChannelChecks7d = ChannelChecksNone
		case seen[judge.ResultReject]:
			item.ChannelChecks7d = ChannelChecksDifference
		case seen[judge.ResultPass]:
			item.ChannelChecks7d = ChannelChecksNoDifference
		default:
			item.ChannelChecks7d = ChannelChecksInconclusive
		}
	}
	sortPublicItems(list.Items)
	return list, nil
}

// publicListBuild builds the list; tests replace it to fail or block.
var publicListBuild = buildPublicModelList

var errPublicListPanicked = errors.New("fingerprint: the public model list build panicked")

// publicListBuildRun is one build in flight, for one generation.
type publicListBuildRun struct {
	done  chan struct{}
	value PublicModelList
	err   error
}

// publicListCache is this node's shared list: the value, when and for which
// generation it was built; InvalidatePublicModelSummaries moves the
// generation on. At most one build runs per generation.
var publicListCache struct {
	sync.Mutex
	value    *PublicModelList
	builtAt  int64
	builtGen uint64
	gen      uint64
	// settings are the settings the generation was started with
	// (publicListSettings): a saved setting moves the generation on.
	settings string
	// dirty counts RefreshPublicModelSummaries calls; builtDirty is the
	// count the value's build started with (a lower one is out of date).
	dirty, builtDirty uint64
	inflight          map[uint64]*publicListBuildRun
	builds            sync.WaitGroup
}

// publicListSettings are the settings a build reads, as one comparable
// string: saving one of them (on any node, through the option API) moves
// this node's list to a new generation without a hook.
func publicListSettings() string {
	s := operation_setting.GetFingerprintSetting()
	return fmt.Sprintf("%t:%t:%d:%d", s.Enabled, s.PublicLogEnabled, s.QuickCheckFreshDays, quickKeepDays(s))
}

// startPublicListBuildLocked returns the build of the current generation,
// starting it at now when none runs; the caller holds the cache lock. A
// build stores its value only when the generation did not move meanwhile; a
// panic is recovered and logged (never its value) and fails the build.
func startPublicListBuildLocked(now int64) *publicListBuildRun {
	c := &publicListCache
	gen := c.gen
	if run := c.inflight[gen]; run != nil {
		return run
	}
	if c.inflight == nil {
		c.inflight = map[uint64]*publicListBuildRun{}
	}
	run := &publicListBuildRun{done: make(chan struct{})}
	c.inflight[gen] = run
	dirty := c.dirty
	c.builds.Go(func() {
		value, err := buildPublicListRecovered(now)
		c.Lock()
		delete(c.inflight, gen)
		if err == nil && c.gen == gen {
			c.value, c.builtAt, c.builtGen, c.builtDirty = &value, now, gen, dirty
		}
		c.Unlock()
		run.value, run.err = value, err
		close(run.done)
	})
	return run
}

// buildPublicListRecovered runs publicListBuild, turning a panic into an
// error.
func buildPublicListRecovered(now int64) (list PublicModelList, err error) {
	defer func() {
		if r := recover(); r != nil {
			common.SysError(common.LogText("fingerprint public model list: the build panicked: %T", r))
			err = errPublicListPanicked
		}
	}()
	return publicListBuild(now)
}

// PublicModelSummaries returns the shared list of listed site names in
// problem-first order. A list built for the current generation within a
// minute is served as it is; one built within two minutes, or refreshed
// since its build started (RefreshPublicModelSummaries), is served at once
// while one background build replaces it; with no list, an older one (an
// idle node: changes that move no generation here, such as judge updates,
// other nodes' writes and time passing, must show on its first request), or
// after an invalidation, the caller waits for the build of the current
// generation (and of a newer one when the generation moves while it waits).
// A failed build serves the last list when there is one. Callers never
// change the returned items.
func PublicModelSummaries(now int64) (PublicModelList, error) {
	c := &publicListCache
	settings := publicListSettings()
	var last *PublicModelList
	for range 3 {
		c.Lock()
		if c.settings != settings {
			c.settings = settings
			c.gen++
		}
		if c.value != nil && c.builtGen == c.gen && now-c.builtAt < publicSummariesMaxStale {
			value := *c.value
			if now < c.builtAt || now-c.builtAt >= publicSummariesTTL || c.builtDirty != c.dirty {
				startPublicListBuildLocked(now)
			}
			c.Unlock()
			return value, nil
		}
		gen := c.gen
		run := startPublicListBuildLocked(now)
		if c.value != nil {
			last = c.value
		}
		c.Unlock()
		<-run.done
		c.Lock()
		moved := c.gen != gen
		c.Unlock()
		if run.err != nil {
			if last != nil {
				common.SysError(common.LogText("fingerprint public model list: the build failed, serving the last list: %v", run.err))
				return *last, nil
			}
			return PublicModelList{}, run.err
		}
		if !moved {
			return run.value, nil
		}
		last = &run.value
	}
	return *last, nil
}

// RefreshPublicModelSummaries marks this node's list out of date without
// making its readers wait: the next request still gets it (while it is
// younger than publicSummariesMaxStale) and starts one background build. It
// is for frequent changes that may show a request later, such as a finished
// site-path quick check: a cold build reads the quick history of the whole
// retention, and checks can finish every minute or two.
func RefreshPublicModelSummaries() {
	publicListCache.Lock()
	publicListCache.dirty++
	publicListCache.Unlock()
}

// InvalidatePublicModelSummaries moves this node's list to a new
// generation: the next request waits for a fresh build (the old list stays
// only as the fallback of a failed build).
func InvalidatePublicModelSummaries() {
	publicListCache.Lock()
	publicListCache.gen++
	publicListCache.Unlock()
}
