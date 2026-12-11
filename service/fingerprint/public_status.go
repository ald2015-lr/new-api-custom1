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
	"sync"
	"time"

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
	// PublicStateRelay: the target is marked relay, whose state is never
	// sent to users.
	PublicStateRelay = "relay"
)

// Values of PublicModelSummary.ChannelChecks7d.
const (
	ChannelChecksNone         = "none"
	ChannelChecksNoDifference = "no_difference"
	ChannelChecksDifference   = "difference_found"
	ChannelChecksInconclusive = "inconclusive"
)

const (
	// publicSummariesTTL is how long, in seconds, a node serves its built
	// summaries.
	publicSummariesTTL = 60
	// publicSummaryWindowDays is the window of the alarm and channel check
	// counts.
	publicSummaryWindowDays = 7
)

// PublicModelSummary is what a signed-in user may read about one enabled
// audit target. It names no channel, cost, batch, key, group, baseline id
// or run.
type PublicModelSummary struct {
	Name                  string   `json:"name"`                   // target public_name
	Relay                 bool     `json:"relay"`                  // the target is marked relay
	State                 string   `json:"state"`                  // consistent | inconsistent | pending_review | insufficient | not_audited | relay
	Reason                string   `json:"reason"`                 // FpModelStatus reason code; "" for not_audited and relay
	ReferenceSource       string   `json:"reference_source"`       // official | openrouter | ""; "" for relay names
	AuditsInWindow        int      `json:"audits_in_window"`       // FpModelStatus.Runs7d; 0 for relay names
	PassesInWindow        int      `json:"passes_in_window"`       // FpModelStatus.Pass7d; 0 for relay names
	IndistinguishableFrom []string `json:"indistinguishable_from"` // reference model keys from notes; [] for relay names
	LastCheckedDay        string   `json:"last_checked_day"`       // UTC YYYY-MM-DD of LastRunAt; "" when none
	LiveAlerts7d          int      `json:"live_alerts_7d"`         // passive alarms of the last 7 days
	ChannelChecks7d       string   `json:"channel_checks_7d"`      // none | no_difference | difference_found | inconclusive
	// QuickCheck is a strong quick-check finding of the last 7 days, shown
	// only while quick_check_public is on and no later check of the same
	// target, path and channel reads otherwise; nil otherwise.
	QuickCheck *PublicQuickCheck `json:"quick_check"`
	// AuditGroup is the user group the target's audits and channel checks
	// go through. It is never sent: the handler keeps a user's item only
	// when the user can call the name through that group.
	AuditGroup string `json:"-"`
}

// PublicQuickCheck is a strong quick-check finding as a user may read it:
// the kind, the family or named model, and the UTC day. Never a channel,
// cost, group or run id.
type PublicQuickCheck struct {
	Kind   string `json:"kind"` // other_family | named_other
	Family string `json:"family"`
	Model  string `json:"model"`
	Day    string `json:"day"`
}

// publicQuickChecks are the strong findings per target: the newest
// finished check of each (target, path, channel) of the last 7 days, kept
// when it is strong (a later different reading replaces it). Two
// statements; nil while quick_check_public is off.
func publicQuickChecks(now int64) (map[int64]*PublicQuickCheck, error) {
	if !operation_setting.GetFingerprintSetting().QuickCheckPublic {
		return nil, nil
	}
	ids, err := model.ListLatestFpQuickCheckIDs(now - quickCheckStrongDays*secondsPerDay)
	if err != nil {
		return nil, err
	}
	rows, err := model.ListFpQuickChecksBrief(ids)
	if err != nil {
		return nil, err
	}
	out := map[int64]*PublicQuickCheck{}
	for _, q := range rows {
		if q.Strength != quickcheck.StrengthStrong || q.FinishedAt < now-quickCheckStrongDays*secondsPerDay {
			continue
		}
		finding := &PublicQuickCheck{Kind: q.Verdict, Family: q.DetectedFamily, Day: time.Unix(q.FinishedAt, 0).UTC().Format(time.DateOnly)}
		if q.Verdict == quickcheck.VerdictNamedOther {
			finding.Model = q.DetectedModel
		}
		if prev := out[q.TargetId]; prev == nil || prev.Day < finding.Day {
			out[q.TargetId] = finding
		}
	}
	return out, nil
}

// publicSummariesCache is this node's last built summaries.
var publicSummariesCache struct {
	sync.Mutex
	at    int64
	items []PublicModelSummary
}

// PublicModelSummaries returns the summaries of the enabled audit targets
// in target order, built at most once a minute per node (like
// AuditedModels), and the build time.
func PublicModelSummaries(now int64) ([]PublicModelSummary, int64, error) {
	publicSummariesCache.Lock()
	defer publicSummariesCache.Unlock()
	c := &publicSummariesCache
	if c.items != nil && now >= c.at && now-c.at < publicSummariesTTL {
		return slices.Clone(c.items), c.at, nil
	}
	targets, err := model.ListFpAuditTargets(true)
	if err != nil {
		return nil, 0, err
	}
	statuses, err := model.ListFpModelStatuses()
	if err != nil {
		return nil, 0, err
	}
	byModel := make(map[string]*model.FpModelStatus, len(statuses))
	for i := range statuses {
		if statuses[i].Path == model.FpPathE2E {
			byModel[statuses[i].ModelKey] = &statuses[i]
		}
	}
	since := now - publicSummaryWindowDays*secondsPerDay
	quickFindings, err := publicQuickChecks(now)
	if err != nil {
		return nil, 0, err
	}
	items := make([]PublicModelSummary, 0, len(targets))
	for _, t := range targets {
		item := PublicModelSummary{Name: t.PublicName, Relay: t.Relay, State: PublicStateNotAudited, IndistinguishableFrom: []string{},
			AuditGroup: auditGroup(&t), QuickCheck: quickFindings[t.Id]}
		st := byModel[t.ModelKey]
		switch {
		case t.Relay:
			item.State = PublicStateRelay
		case st != nil && st.State != "":
			item.State, item.Reason, item.ReferenceSource = st.State, st.Reason, st.BaselineSource
			item.AuditsInWindow, item.PassesInWindow = st.Runs7d, st.Pass7d
			// Only this member of the admin notes is read.
			var notes struct {
				IndistinguishableFrom []string `json:"indistinguishable_from"`
			}
			if st.Notes != "" && common.UnmarshalJsonStr(st.Notes, &notes) == nil && notes.IndistinguishableFrom != nil {
				item.IndistinguishableFrom = notes.IndistinguishableFrom
			}
		}
		if st != nil && st.LastRunAt > 0 {
			item.LastCheckedDay = time.Unix(st.LastRunAt, 0).UTC().Format(time.DateOnly)
		}
		_, alarms, err := model.ListFpPassiveAlarms(model.FpPassiveAlarmFilter{ModelKey: t.ModelKey, Since: since}, 0, 1)
		if err != nil {
			return nil, 0, err
		}
		item.LiveAlerts7d = int(alarms)
		checks, err := model.ListFpChannelRunResultsSinceTx(model.DB, t.ModelKey, since)
		if err != nil {
			return nil, 0, err
		}
		// Any REJECT in the window is a difference, else any PASS none;
		// a newer pending or cancelled run never hides it.
		results := map[string]bool{}
		for _, r := range checks {
			results[r.Result] = true
		}
		switch {
		case len(checks) == 0:
			item.ChannelChecks7d = ChannelChecksNone
		case results[judge.ResultReject]:
			item.ChannelChecks7d = ChannelChecksDifference
		case results[judge.ResultPass]:
			item.ChannelChecks7d = ChannelChecksNoDifference
		default:
			item.ChannelChecks7d = ChannelChecksInconclusive
		}
		items = append(items, item)
	}
	c.at, c.items = now, items
	return slices.Clone(items), now, nil
}

// InvalidatePublicModelSummaries drops this node's cached summaries.
func InvalidatePublicModelSummaries() {
	publicSummariesCache.Lock()
	publicSummariesCache.items = nil
	publicSummariesCache.Unlock()
}
