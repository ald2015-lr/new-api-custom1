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

package judge

import (
	"cmp"
	"math"
	"slices"
)

// Public states of a model on the end-to-end path (spec §4.2).
const (
	StateConsistent    = "consistent"
	StatePendingReview = "pending_review"
	StateInconsistent  = "inconsistent"
	StateInsufficient  = "insufficient"
)

const secondsPerDay = 24 * 60 * 60

// ConsistentWindowDays is the look-back window of the state "consistent"
// of a model audited daily (spec §4.2: the last 7 days); StateInput.
// WindowDays replaces it for a model audited every N days.
const ConsistentWindowDays = 7

// RunSummary is one finished audit of a model and path. At is its finish
// time in Unix seconds; Result is a Decision result (any other value counts
// like INCONCLUSIVE); BatchIDs are the probe batches it used; Confirm marks a
// confirmation audit (spec §11.1 fingerprint_confirm). BHDismissed is set by
// the caller on a p-value REJECT that the daily Benjamini–Hochberg pass did
// not count as a discovery (spec §4.5, DailyBH); it is never set on a
// hard-evidence REJECT. A dismissed REJECT does not show as pending_review,
// but it stays unhandled until its confirmation audit, so the caller
// schedules a confirmation for every REJECT, dismissed or not.
type RunSummary struct {
	At          int64    `json:"at"`
	Result      string   `json:"result"`
	BatchIDs    []string `json:"batch_ids"`
	Confirm     bool     `json:"confirm"`
	BHDismissed bool     `json:"bh_dismissed"`
	// BaselineID is the baseline the run was judged against (0 when
	// unknown); only StateInput.StaleBaselines reads it.
	BaselineID int64 `json:"baseline_id,omitempty"`
	// StartedAt is when the run started (0 when unknown); only the review
	// re-check guard reads it, for a confirmation.
	StartedAt int64 `json:"started_at,omitempty"`
}

// StateInput is what NextModelState needs about one model and path. Runs
// must cover at least the last WindowDays days and every run since the
// oldest REJECT that is still waiting for its confirmation; runs after Now
// are ignored and
// equal times keep their input order. BaselineFresh comes from
// IsBaselineFresh. IncidentOpen and IncidentResolvedAt describe the model's
// latest incident: whether it is still open, and when it was marked handled
// (Unix seconds; 0 while it is open or when there is none). Current is the
// stored state, used to carry an "inconsistent" episode whose confirming
// runs are older than Runs.
type StateInput struct {
	Now                int64        `json:"now"`
	Runs               []RunSummary `json:"runs"`
	BaselineFresh      bool         `json:"baseline_fresh"`
	IncidentOpen       bool         `json:"incident_open"`
	IncidentResolvedAt int64        `json:"incident_resolved_at"`
	Current            string       `json:"current"`
	// WindowDays is the look-back window of the state "consistent" in days
	// (0: ConsistentWindowDays): longer for a model audited every N days,
	// so that it holds several of its audits.
	WindowDays int `json:"window_days,omitempty"`
	// StaleBaselines maps a baseline to when it was marked stale; nil
	// unless the review re-check guard is on, non-nil (possibly empty)
	// while it is. A run judged against a baseline that was stale when it
	// finished decides no review, an open review closes unconfirmed when a
	// baseline one of its REJECTs was judged against is marked stale, and a
	// confirmation that started before the review's first REJECT finished
	// does not decide it.
	StaleBaselines map[int64]int64 `json:"stale_baselines,omitempty"`
}

// IsBaselineFresh reports whether a baseline whose last passed drift check
// (or registration) was at verifiedAt (Unix seconds, 0 = never) may still
// back the public state at now (spec §8.5: not after BaselineMaxAgeDays).
func IsBaselineFresh(verifiedAt, now int64, th Thresholds) bool {
	return verifiedAt > 0 && now-verifiedAt <= int64(th.BaselineMaxAgeDays)*secondsPerDay
}

// NextModelState derives the public state of a model and path and a
// snake_case reason (spec §4.2). It replays the runs in time order:
//
//   - A REJECT opens a review (spec §4.2 pending_review). Further REJECTs
//     join it, and the review's batches are the union of theirs.
//   - The review ends with the first later confirmation audit that is PASS
//     or REJECT and shares no batch with the review (spec §4.2: another,
//     non-overlapping batch): PASS dismisses the REJECT, REJECT confirms it
//     and opens an "inconsistent" episode. Ordinary audits, inconclusive
//     confirmations and confirmations that reuse a batch leave it open.
//   - With StaleBaselines (the review re-check guard), a review also ends,
//     unconfirmed, when a baseline one of its REJECTs was judged against is
//     marked stale: the reference itself moved, so the REJECT is no
//     evidence against the channel. A run judged against a baseline that
//     was already stale when it finished neither opens, joins nor ends a
//     review. A confirmation that started (StartedAt) before the review's
//     first REJECT finished was never held for that review's re-check: it
//     counts like an ordinary audit. None of these rules touches an open
//     episode.
//   - An episode lasts until InconsistentClearPasses consecutive PASS audits
//     have run and its incident is handled (spec §4.2 rule 1); any other
//     result restarts the count. A stored state "inconsistent" counts as an
//     episode open before the first run, whose incident is handled when
//     IncidentOpen is false. An episode confirmed within Runs needs an
//     incident marked handled at or after its confirming run
//     (IncidentResolvedAt), since the caller opens that incident only once
//     it sees the confirmation; an older incident does not end it.
//
// Then, in this order:
//
//  1. an open episode → inconsistent (confirmed_reject when it is new,
//     incident_open when only the incident blocks the end,
//     awaiting_clear_passes otherwise);
//  2. a stale baseline → insufficient, baseline_stale (spec §8.5: a stale
//     baseline no longer backs the public state);
//  3. an open review with a REJECT not dismissed by the daily BH pass →
//     pending_review, review_pending (spec §4.2, §4.5);
//  4. an open review whose REJECTs were all dismissed by BH → insufficient,
//     review_unconfirmed: it does not show as pending_review, but its REJECT
//     is not handled until the confirmation audit, which can still confirm
//     it, so "consistent" is not allowed (spec §4.2: no unhandled REJECT);
//  5. at least ConsistentMinPass7d PASS audits in the last WindowDays days
//     (7 by default) → consistent, passes_in_window (spec §4.2; inconclusive
//     audits neither count nor block);
//  6. otherwise insufficient, too_few_passes (spec §4.2: too few audits or
//     too many failed ones).
func NextModelState(in StateInput, th Thresholds) (state string, reason string) {
	r := replay(in, th)
	switch {
	case r.episode && in.Current != StateInconsistent:
		return StateInconsistent, "confirmed_reject"
	case r.episode && r.streak >= r.clearPasses:
		return StateInconsistent, "incident_open"
	case r.episode:
		return StateInconsistent, "awaiting_clear_passes"
	case !in.BaselineFresh:
		return StateInsufficient, "baseline_stale"
	case r.reviewOpen && r.reviewShown:
		return StatePendingReview, "review_pending"
	case r.reviewOpen:
		return StateInsufficient, "review_unconfirmed"
	}
	passes := 0
	since := in.Now - int64(cmp.Or(max(in.WindowDays, 0), ConsistentWindowDays))*secondsPerDay
	for _, i := range r.order {
		if run := in.Runs[i]; run.Result == ResultPass && run.At > since {
			passes++
		}
	}
	if passes >= max(th.ConsistentMinPass7d, 1) {
		return StateConsistent, "passes_in_window"
	}
	return StateInsufficient, "too_few_passes"
}

// ReviewInfo is the open review after replaying in.Runs exactly as
// NextModelState does, and the episode the replay ends in.
//
// Open is set while a REJECT waits for its confirmation; Shown when one of
// its REJECTs was not dismissed by the daily BH pass; Since is the At of its
// oldest REJECT (0 when no review is open); BatchIDs is the union of its
// REJECTs' batches, the batches its confirmation must not reuse. Runs are
// the positions in in.Runs of its REJECTs, oldest first.
//
// EpisodeOpen is set while an "inconsistent" episode lasts. ConfirmedAt is
// the At of the confirmation that opened it within Runs (0 for an episode
// carried in by Current or when none is open), and Confirmed the positions
// in in.Runs of the REJECTs of the review that confirmation closed followed
// by the confirmation itself (nil for an episode carried in by Current).
type ReviewInfo struct {
	Open        bool     `json:"open"`
	Shown       bool     `json:"shown"`
	Since       int64    `json:"since"`
	BatchIDs    []string `json:"batch_ids"`
	Runs        []int    `json:"runs"`
	EpisodeOpen bool     `json:"episode_open"`
	ConfirmedAt int64    `json:"confirmed_at"`
	Confirmed   []int    `json:"confirmed"`
}

// Review replays in.Runs as NextModelState does and returns the open review
// and episode (spec §4.2).
func Review(in StateInput, th Thresholds) ReviewInfo {
	r := replay(in, th)
	info := ReviewInfo{BatchIDs: []string{}, Runs: []int{}}
	if r.reviewOpen {
		info.Open, info.Shown = true, r.reviewShown
		info.Since = in.Runs[r.reviewRuns[0]].At
		info.Runs = r.reviewRuns
		for _, i := range r.reviewRuns {
			for _, id := range in.Runs[i].BatchIDs {
				if id != "" && !slices.Contains(info.BatchIDs, id) {
					info.BatchIDs = append(info.BatchIDs, id)
				}
			}
		}
	}
	if r.episode {
		info.EpisodeOpen = true
		if r.confirmedAt != math.MinInt64 {
			info.ConfirmedAt, info.Confirmed = r.confirmedAt, r.confirmedRuns
		}
	}
	return info
}

// replayState is where the replay of a model's runs ends.
type replayState struct {
	// order are the positions in in.Runs of the runs at or before Now, in
	// time order (equal times keep their input order).
	order       []int
	clearPasses int
	episode     bool
	// confirmedAt is when the open episode was confirmed; an episode carried
	// in by Current was confirmed before Runs (math.MinInt64).
	confirmedAt int64
	// confirmedRuns are the REJECTs of the review the episode's
	// confirmation closed, then the confirmation.
	confirmedRuns []int
	streak        int
	reviewOpen    bool
	reviewShown   bool
	reviewBatches []string
	// reviewRuns are the open review's REJECTs.
	reviewRuns []int
}

// replay replays the runs in time order (see NextModelState).
func replay(in StateInput, th Thresholds) replayState {
	r := replayState{order: make([]int, 0, len(in.Runs)), clearPasses: max(th.InconsistentClearPasses, 1),
		episode: in.Current == StateInconsistent, confirmedAt: math.MinInt64}
	for i, run := range in.Runs {
		if run.At <= in.Now {
			r.order = append(r.order, i)
		}
	}
	slices.SortStableFunc(r.order, func(a, b int) int { return cmp.Compare(in.Runs[a].At, in.Runs[b].At) })

	for _, i := range r.order {
		run := in.Runs[i]
		if !r.episode && r.reviewOpen && r.reviewStaleAt(in) <= run.At {
			r.closeReview()
		}
		if r.episode {
			if run.Result == ResultPass {
				r.streak++
			} else {
				r.streak = 0
			}
			if r.streak >= r.clearPasses && !in.IncidentOpen && in.IncidentResolvedAt >= r.confirmedAt {
				r.episode, r.streak = false, 0
				r.confirmedAt, r.confirmedRuns = math.MinInt64, nil
			}
			continue
		}
		if staleAt, ok := in.StaleBaselines[run.BaselineID]; ok && run.BaselineID != 0 && staleAt <= run.At {
			continue
		}
		conclusive := run.Result == ResultPass || run.Result == ResultReject
		overlaps := slices.ContainsFunc(run.BatchIDs, func(id string) bool {
			return id != "" && slices.Contains(r.reviewBatches, id)
		})
		// Under the guard, a confirmation already running when the review
		// opened was not held for its re-check, so it decides nothing.
		early := in.StaleBaselines != nil && r.reviewOpen && run.StartedAt > 0 && run.StartedAt < in.Runs[r.reviewRuns[0]].At
		if r.reviewOpen && run.Confirm && conclusive && !overlaps && !early {
			r.episode, r.confirmedAt = run.Result == ResultReject, run.At
			if r.episode {
				r.confirmedRuns = append(slices.Clone(r.reviewRuns), i)
			} else {
				r.confirmedAt = math.MinInt64
			}
			r.closeReview()
			continue
		}
		if run.Result == ResultReject {
			r.reviewOpen = true
			r.reviewShown = r.reviewShown || !run.BHDismissed
			r.reviewBatches = append(r.reviewBatches, run.BatchIDs...)
			r.reviewRuns = append(r.reviewRuns, i)
		}
	}
	if !r.episode && r.reviewOpen && r.reviewStaleAt(in) <= in.Now {
		r.closeReview()
	}
	return r
}

// closeReview ends the open review.
func (r *replayState) closeReview() {
	r.reviewOpen, r.reviewShown, r.reviewBatches, r.reviewRuns = false, false, nil, nil
}

// reviewStaleAt is the earliest time a baseline one of the open review's
// REJECTs was judged against was marked stale (in.StaleBaselines), or
// math.MaxInt64.
func (r *replayState) reviewStaleAt(in StateInput) int64 {
	at := int64(math.MaxInt64)
	for _, i := range r.reviewRuns {
		if staleAt, ok := in.StaleBaselines[in.Runs[i].BaselineID]; ok && in.Runs[i].BaselineID != 0 {
			at = min(at, staleAt)
		}
	}
	return at
}
