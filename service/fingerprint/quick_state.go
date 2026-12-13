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
	"slices"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/quickcheck"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// The quick basis of a site name's public state. A quick check tells the
// vendor and, for some models, the generation, never the close models of
// one vendor; its readings are derived on read from the succeeded site-path
// rows of the name (joined by exact public name, so a delete and re-add
// keeps the history):
//   - a first accusable finding is only pending review; it becomes a
//     mismatch when an earlier accusable finding with the same key finished
//     at least quickRepeatMinGap before it on an earlier UTC day within
//     quickCheckStrongDays (the repeat rule, quickCheckRepeated);
//   - a pending review clears on one later consistent reading, a mismatch
//     only after quickClearPasses consistent readings on two UTC days at
//     least quickRepeatMinGap apart, and it stays until then (even past the
//     freshness window) or until retention deletes its rows;
//   - a reading older than quick_check_fresh_days no longer counts.

const (
	// quickClearPasses consistent readings on two UTC days clear a mismatch.
	quickClearPasses = 2
	// quickRepeatMinGap is the least time between the two findings of a
	// mismatch, and between the two passes that clear it.
	quickRepeatMinGap = 20 * 3600
	// quickConfirmedRecheckAge is how old the newest reading of a mismatch
	// is before the planner checks it again.
	quickConfirmedRecheckAge = 40 * 3600
)

// Kinds of site names for quick checks.
const (
	// quickNameSupported: the name's own claim is one the engine reads.
	quickNameSupported = "supported"
	// quickNameUnsupported: a known family the engine has no tables for
	// (gpt-4o, llama-4 ...): a check only ever reads no_reading.
	quickNameUnsupported = "unsupported"
	// quickNameAlias: the name says no family at all (best-coder): what it
	// serves cannot be checked against its name.
	quickNameAlias = "alias"
)

// Reasons of a quick-basis public state.
const (
	QuickReasonConsistent   = "quick_consistent"
	QuickReasonUnconfirmed  = "quick_unconfirmed"
	QuickReasonConfirmed    = "quick_confirmed"
	QuickReasonInconclusive = "quick_inconclusive"
	QuickReasonNoReading    = "quick_no_reading"
	QuickReasonUnsupported  = "quick_unsupported"
	QuickReasonAlias        = "quick_alias"
	QuickReasonStale        = "quick_stale"
)

// quickNameKindOf is the kind of a name from its own claim.
func quickNameKindOf(claim quickcheck.Claim) string {
	switch {
	case claim.Family == "":
		return quickNameAlias
	case claim.Supported():
		return quickNameSupported
	}
	return quickNameUnsupported
}

// quickClaim is what a check of a name judges and whether its finding may
// accuse publicly.
type quickClaim struct {
	claim quickcheck.Claim
	// accusable: the judged claim names exactly one model the engine knows.
	accusable bool
	// mappingDiffers: the channels map the name to a recognised model with
	// another identity, so a consistent reading vouches for nothing.
	mappingDiffers bool
}

// quickClaimOf is the claim a check of name judges, given the upstream
// models its channels map it to (the site path: all of them; the channel
// path: that channel's). The name's own claim is judged unless it names no
// family (an alias, judged against the mapping for diagnosis only, never
// accusing) or names a model only up to a decoration that the mapping
// writes exactly with the same identity (claude-opus-4-7-vip mapped to
// claude-opus-4-7 judges claude-opus-4-7). A mapping to a recognised model
// of another identity never lets a reading pass (gpt-5.5-vip mapped to
// gpt-5.5: the engine cannot tell a marketing suffix from a real variant).
func quickClaimOf(name string, upstreams []string) quickClaim {
	nameReal, _ := RealModelOf(name, nil)
	nameClaim := quickcheck.NewClaim(nameReal)
	mappedReal, _ := RealModelOf(name, upstreams)
	mappedClaim := quickcheck.NewClaim(mappedReal)
	switch {
	case nameClaim.Family == "":
		return quickClaim{claim: mappedClaim}
	case mappedReal == nameReal || mappedClaim.Family == "" || mappedClaim.Identity() == nameClaim.Identity():
		claim := nameClaim
		if !nameClaim.Exact() && mappedClaim.Exact() && mappedClaim.Identity() == nameClaim.Identity() {
			claim = mappedClaim
		}
		return quickClaim{claim: claim, accusable: claim.Exact()}
	}
	return quickClaim{claim: nameClaim, accusable: nameClaim.Exact(), mappingDiffers: true}
}

// quickReadingFor is the reading of a succeeded check of qc and the key a
// finding names: a backtested accusation (StrongCandidate) of an accusable
// claim is a finding; a consistent verdict is consistent unless the mapping
// differs; no_reading tells an unsupported claim apart; anything else is
// inconclusive.
func quickReadingFor(result quickcheck.Result, path quickcheck.Path, qc quickClaim) (reading, accuseKey string) {
	if result.Verdict == quickcheck.VerdictNoReading || result.Verdict == "" {
		if slices.Contains(result.Abstain, "claim_not_covered") {
			return model.FpQuickReadingUnsupported, ""
		}
		return model.FpQuickReadingNoReading, ""
	}
	if key, ok := quickcheck.StrongCandidate(result, path); ok && qc.accusable {
		return model.FpQuickReadingFinding, key
	}
	if result.Verdict == quickcheck.VerdictConsistent {
		if qc.mappingDiffers {
			return model.FpQuickReadingMappingDiffers, ""
		}
		return model.FpQuickReadingConsistent, ""
	}
	return model.FpQuickReadingInconclusive, ""
}

// effectiveQuickReading is the reading of a succeeded row; a row written
// before the reading column is derived from its verdict and never accuses
// (consistent only when it judged the name's own model).
func effectiveQuickReading(q *model.FpQuickCheck, nameReal, kind string) string {
	if q.Reading != "" {
		return q.Reading
	}
	switch q.Verdict {
	case quickcheck.VerdictConsistent:
		if q.ClaimedModel == nameReal {
			return model.FpQuickReadingConsistent
		}
		return model.FpQuickReadingInconclusive
	case quickcheck.VerdictNoReading, "":
		if kind == quickNameUnsupported {
			return model.FpQuickReadingUnsupported
		}
		return model.FpQuickReadingNoReading
	}
	return model.FpQuickReadingInconclusive
}

// quickReading is one succeeded site-path check of a name as its quick
// state reads it.
type quickReading struct {
	id      int64
	at      int64 // finished_at
	reading string
	// strong: a finding that repeated an earlier one (the repeat rule).
	strong bool
	key    string
	// legacyStrong: a row written before the reading column with strength
	// strong (never accusing; the planner checks such names first).
	legacyStrong bool
	costUSD      float64
}

// quickReadingOf maps a row of the name.
func quickReadingOf(q *model.FpQuickCheck, nameReal, kind string) quickReading {
	reading := effectiveQuickReading(q, nameReal, kind)
	return quickReading{id: q.Id, at: q.FinishedAt, reading: reading, key: q.AccuseKey, costUSD: q.CostUsd,
		strong:       reading == model.FpQuickReadingFinding && q.Strength == quickcheck.StrengthStrong,
		legacyStrong: q.Reading == "" && q.Strength == quickcheck.StrengthStrong}
}

// quickState is the quick basis of a name (State "" when it has none: a
// supported name never checked).
type quickState struct {
	State          string
	Reason         string
	EventDay       string
	ClearPasses    int
	Audits         int
	Passes         int
	WindowDays     int
	LastCheckedDay string
}

// utcDay is the UTC date of a unix time, "" for 0.
func utcDay(at int64) string {
	if at <= 0 {
		return ""
	}
	return time.Unix(at, 0).UTC().Format(time.DateOnly)
}

// quickStateOf is the quick state of a name from its readings, oldest
// first: the readings of the freshness window of freshDays days, plus, when
// its newest strong reading is older, every reading since that one.
// lastSuccessAt is its newest succeeded reading of all.
func quickStateOf(rows []quickReading, lastSuccessAt, now int64, freshDays int, kind string) quickState {
	windowStart := now - int64(freshDays)*secondsPerDay
	st := quickState{WindowDays: freshDays}
	newestAt := lastSuccessAt
	if len(rows) > 0 {
		newestAt = max(newestAt, rows[len(rows)-1].at)
	}
	st.LastCheckedDay = utcDay(newestAt)
	first := slices.IndexFunc(rows, func(r quickReading) bool { return r.at >= windowStart })
	var window []quickReading
	if first >= 0 {
		window = rows[first:]
	}
	st.Audits = len(window)
	for _, r := range window {
		if r.reading == model.FpQuickReadingConsistent {
			st.Passes++
		}
	}
	if kind == quickNameAlias {
		st.State, st.Reason = judge.StateInsufficient, QuickReasonAlias
		return st
	}

	// A mismatch: the newest strong finding, cleared only by two passes on
	// two days at least quickRepeatMinGap apart after it (or after a later
	// finding, which restarts the clearing).
	strongAt := -1
	for i := len(rows) - 1; i >= 0 && strongAt < 0; i-- {
		if rows[i].strong {
			strongAt = i
		}
	}
	if strongAt >= 0 {
		base := strongAt
		for i := len(rows) - 1; i > strongAt; i-- {
			if rows[i].reading == model.FpQuickReadingFinding {
				base = i
				break
			}
		}
		firstPass, lastPass := int64(0), int64(0)
		for _, r := range rows[base+1:] {
			if r.reading != model.FpQuickReadingConsistent {
				continue
			}
			if firstPass == 0 {
				firstPass = r.at
			}
			lastPass = r.at
		}
		cleared := firstPass > 0 && utcDay(firstPass) != utcDay(lastPass) && lastPass-firstPass >= quickRepeatMinGap
		if !cleared {
			st.State, st.Reason = judge.StateInconsistent, QuickReasonConfirmed
			st.EventDay, st.ClearPasses = utcDay(rows[strongAt].at), quickClearPasses
			return st
		}
	}

	// A pending review: a finding of the window no pass followed.
	pendingAt := int64(0)
	passed := false
	for _, r := range slices.Backward(window) {
		switch r.reading {
		case model.FpQuickReadingConsistent:
			passed = true
		case model.FpQuickReadingFinding:
			if !passed {
				pendingAt = r.at
			}
		}
	}
	if pendingAt > 0 {
		st.State, st.Reason, st.EventDay = judge.StatePendingReview, QuickReasonUnconfirmed, utcDay(pendingAt)
		return st
	}

	switch {
	case len(window) > 0:
		switch window[len(window)-1].reading {
		case model.FpQuickReadingConsistent:
			st.State, st.Reason = judge.StateConsistent, QuickReasonConsistent
		case model.FpQuickReadingNoReading:
			st.State, st.Reason = judge.StateInsufficient, QuickReasonNoReading
		case model.FpQuickReadingUnsupported:
			st.State, st.Reason = judge.StateInsufficient, QuickReasonUnsupported
		default:
			st.State, st.Reason = judge.StateInsufficient, QuickReasonInconclusive
		}
	case lastSuccessAt > 0:
		st.State, st.Reason = judge.StateInsufficient, QuickReasonStale
	case kind == quickNameUnsupported:
		st.State, st.Reason = judge.StateInsufficient, QuickReasonUnsupported
	}
	return st
}

// quickKeepDays is how long quick rows are kept: the retention setting,
// and at least as long as a result stays valid (and the repeat window).
func quickKeepDays(s *operation_setting.FingerprintSetting) int {
	return max(s.QuickCheckRetentionDays, s.QuickCheckFreshDays+1, quickCheckStrongDays+1)
}

// quickHistory is the quick history of one site name.
type quickHistory struct {
	nameReal string
	kind     string
	// rows are its readings oldest first: the freshness window, and
	// everything since its newest strong reading when that is older.
	rows        []quickReading
	lastSuccess int64
	lastStrong  int64
	state       quickState
}

// newestFindingAt is the finish time of the newest finding (0 when none).
func (h *quickHistory) newestFindingAt() int64 {
	for _, r := range slices.Backward(h.rows) {
		if r.reading == model.FpQuickReadingFinding {
			return r.at
		}
	}
	return 0
}

// newestAt is the finish time of the newest reading (0 when none).
func (h *quickHistory) newestAt() int64 {
	if len(h.rows) == 0 {
		return h.lastSuccess
	}
	return max(h.lastSuccess, h.rows[len(h.rows)-1].at)
}

// quickHistories loads the quick history and state of every name of
// targets at now: one GROUP BY of the newest readings per name, one read of
// the window's readings, and only for the names whose newest strong reading
// is older than the window one read per 500 such names, whatever the
// number of names. Names are compared exactly in Go.
func quickHistories(now int64, targets []model.FpAuditTarget, s *operation_setting.FingerprintSetting) (map[string]*quickHistory, error) {
	out := make(map[string]*quickHistory, len(targets))
	for _, t := range targets {
		if _, ok := out[t.PublicName]; ok {
			continue
		}
		nameReal, _ := RealModelOf(t.PublicName, nil)
		out[t.PublicName] = &quickHistory{nameReal: nameReal, kind: quickNameKindOf(quickcheck.NewClaim(nameReal))}
	}
	if len(out) == 0 {
		return out, nil
	}
	last, err := model.ListFpQuickLastByName(now - int64(quickKeepDays(s)+2)*secondsPerDay)
	if err != nil {
		return nil, err
	}
	for _, row := range last {
		if h := out[row.PublicName]; h != nil {
			h.lastSuccess, h.lastStrong = max(h.lastSuccess, row.LastSuccess), max(h.lastStrong, row.LastStrong)
		}
	}
	windowStart := now - int64(s.QuickCheckFreshDays)*secondsPerDay
	readings, err := model.ListFpQuickReadingsSince(windowStart)
	if err != nil {
		return nil, err
	}
	for i := range readings {
		if h := out[readings[i].PublicName]; h != nil {
			h.rows = append(h.rows, quickReadingOf(&readings[i], h.nameReal, h.kind))
		}
	}

	// The names whose mismatch may be older than the window.
	var old []string
	for name, h := range out {
		if h.lastStrong > 0 && h.lastStrong < windowStart {
			old = append(old, name)
		}
	}
	slices.Sort(old)
	for start := 0; start < len(old); start += 500 {
		chunk := old[start:min(start+500, len(old))]
		from := windowStart
		for _, name := range chunk {
			from = min(from, out[name].lastStrong)
		}
		rows, err := model.ListFpQuickReadingsOfNamesSince(chunk, from, windowStart)
		if err != nil {
			return nil, err
		}
		earlier := map[string][]quickReading{}
		for i := range rows {
			h := out[rows[i].PublicName]
			if h == nil || h.lastStrong == 0 || h.lastStrong >= windowStart || rows[i].FinishedAt < h.lastStrong {
				continue
			}
			earlier[rows[i].PublicName] = append(earlier[rows[i].PublicName], quickReadingOf(&rows[i], h.nameReal, h.kind))
		}
		for name, rows := range earlier {
			out[name].rows = append(rows, out[name].rows...)
		}
	}
	for _, h := range out {
		h.state = quickStateOf(h.rows, h.lastSuccess, now, s.QuickCheckFreshDays, h.kind)
	}
	return out, nil
}
