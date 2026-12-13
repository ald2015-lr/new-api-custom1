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
	"fmt"
	"math"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/quickcheck"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/tokenkit"

	"gorm.io/gorm"
)

// Key-less quick checks (the quickcheck package's identity signals) of the
// site names, the default audit: on the site path through the public API
// with the audit account, or per channel through one channel's relay
// adaptor (a root diagnostic). They are heuristic readings, never in
// fp_runs or the transparency log: the succeeded site-path readings feed
// the public state as the quick basis (quick_state.go). They spend from
// their own budget pool (quick), capped in USD and tokens whatever
// budget_unit says.

const (
	quickCheckRequestTimeout = 60 * time.Second
	quickCheckWholeTimeout   = 8 * time.Minute
	quickCheckClaimWindow    = 4 * time.Minute
	quickCheckConcurrency    = 3
	quickCheckTokenParallel  = 3
	quickCheckStaleAfter     = 600
	quickCheckTouchEvery     = 5
	// quickCheckPaddingFloor is the relay padding a token estimate allows
	// for at least; quickCheckPaddingFactor scales the last observed one.
	quickCheckPaddingFloor  = 8000
	quickCheckPaddingFactor = 1.2
	// quickCheckManualOverrun stops a manual check whose projection
	// exceeds this share of the estimate root confirmed.
	quickCheckManualOverrun = 1.5
	quickCheckStrongDays    = 7
	quickCheckMaxTargets    = 50
	quickCheckMaxNames      = 500
	quickCheckEstimateSlack = 0.005
	quickCheckQueueDropDays = 30
	quickCheckLatestTTL     = 5
	// A scheduled check reserves for the relay padding it last observed
	// (quickScheduledPaddingFactor of it, at least quickScheduledPaddingFloor)
	// once one was observed; before that, like a manual check.
	quickScheduledPaddingFloor  = 1000
	quickScheduledPaddingFactor = 1.5
	// Scheduled checks of a UTC day: re-checks within its first
	// quickRecheckWindow (but at least quickRepeatMinGap after the finding),
	// the rotation from quickRotationStart for quickRotationWindow.
	quickRecheckWindow  = 2 * 3600
	quickRotationStart  = 2 * 3600
	quickRotationWindow = 18 * 3600
	// The daily plan's capacity per audit group: quickPlanDutyCycle of the
	// day's remaining seconds over the mean duration of the group's newest
	// quickPlanDurationRows site-path checks (quickPlanDefaultDuration
	// without any, at least quickPlanMinDuration), less its backlog. A task
	// run claims for four minutes and the next run starts five minutes after
	// it ends, and one site-path check runs at a time per group.
	quickPlanDutyCycle       = 0.4
	quickPlanDurationRows    = 200
	quickPlanDefaultDuration = 90
	quickPlanMinDuration     = 20
	// Budget shares of the plan: re-checks take at most half of the daily
	// cap while other names wait (the first one only has to fit the cap);
	// the rotation stops at 90 % of it.
	quickPlanRecheckShare  = 0.5
	quickPlanRotationShare = 0.9
	// quickPlanExpectedFactor turns the cost of a name's newest check into
	// its expected cost.
	quickPlanExpectedFactor = 1.2
)

// Skip reasons of an estimate item.
const (
	QuickSkipNoAuditAccount    = "no_audit_account"
	QuickSkipE2ENotConfigured  = "e2e_not_configured"
	QuickSkipAccountBalanceLow = "account_balance_low"
	QuickSkipNoChannel         = "no_channel"
	QuickSkipNameInvalid       = "name_invalid"
	QuickSkipAlreadyQueued     = "already_queued"
	QuickSkipPriceUnknown      = "price_unknown"
	// QuickSkipAliasName: a scheduled check of a name that says no model
	// could not vouch for it (the user page shows "cannot be verified").
	QuickSkipAliasName = "alias_name"
	// QuickSkipNotSupported: the claim is outside the engine's tables (also
	// a model id of a vendor it has no tables for, quickNameOtherVendor); a
	// scheduled check could only read no_reading or judge the mapping.
	QuickSkipNotSupported = "not_supported"
	// QuickSkipOverDailyCap: the worst case a scheduled check reserves is
	// above the daily USD cap, so admission would refuse it every day.
	QuickSkipOverDailyCap = "over_daily_cap"
	// QuickSkipMappingDiffers: a decorated name (gpt-5.5-vip) its channels
	// map to a recognised model of another identity: a reading is never
	// consistent and never accuses, so a scheduled check could not change
	// its card (deep comparison can check it).
	QuickSkipMappingDiffers = "mapping_differs"
)

// quickSiteRefusedKey is the error of a site-path check the site turned
// away itself (quickSiteRefusal): a failure of the site, not a reading.
const quickSiteRefusedKey = "The site refused the quick check itself (HTTP {{status}}, {{code}}); this is not a reading and cost nothing"

var (
	errQuickCheckRelayPadding = common.NewMessage("The relay adds a long hidden prompt; the check would cost more than confirmed and was stopped")
	errQuickCheckPanicked     = common.NewMessage("The quick check stopped because of an internal error")
	errQuickCheckStale        = common.NewMessage("Quick check {{id}} stopped unexpectedly")
	errQuickBudget            = common.NewMessage("Not enough quick-check budget today: {{left}} USD left, {{needed}} USD needed")
	errQuickTokenBudget       = common.NewMessage("Not enough quick-check token budget today: {{left}} tokens left, {{needed}} tokens needed")
)

// ---------------------------------------------------------------------------
// Views
// ---------------------------------------------------------------------------

// QuickCheckBrief is a quick check in a list cell.
type QuickCheckBrief struct {
	Id             int64  `json:"id"`
	Path           string `json:"path"`
	ChannelId      int    `json:"channel_id"`
	Status         string `json:"status"`
	Verdict        string `json:"verdict"`
	DetectedFamily string `json:"detected_family"`
	DetectedModel  string `json:"detected_model"`
	Strength       string `json:"strength"`
	FinishedAt     int64  `json:"finished_at"`
	// Reading is what the check says publicly (model.FpQuickReading*, ""
	// unless it succeeded); TriggerKind manual | daily | confirm.
	Reading     string `json:"reading"`
	TriggerKind string `json:"trigger_kind"`
}

func quickCheckBrief(q *model.FpQuickCheck) QuickCheckBrief {
	return QuickCheckBrief{Id: q.Id, Path: q.Path, ChannelId: q.ChannelId, Status: q.Status, Verdict: q.Verdict,
		DetectedFamily: q.DetectedFamily, DetectedModel: q.DetectedModel, Strength: q.Strength, FinishedAt: q.FinishedAt,
		Reading: q.Reading, TriggerKind: q.TriggerKind}
}

// QuickCheckView is a quick check as root sees it; Signals only on the
// detail read.
type QuickCheckView struct {
	QuickCheckBrief
	TargetId        int64             `json:"target_id"`
	PublicName      string            `json:"public_name"`
	ChannelName     string            `json:"channel_name"`
	AuditGroup      string            `json:"audit_group"`
	CheckSet        string            `json:"check_set"`
	ClaimedFamily   string            `json:"claimed_family"`
	ClaimedModel    string            `json:"claimed_model"`
	Decisive        []string          `json:"decisive"`
	Abstain         []string          `json:"abstain"`
	RequestsPlanned int               `json:"requests_planned"`
	RequestsSent    int               `json:"requests_sent"`
	TokensUsed      int64             `json:"tokens_used"`
	CostUsd         float64           `json:"cost_usd"`
	EstimateUsd     float64           `json:"estimate_usd"`
	PriceBasis      string            `json:"price_basis"`
	Error           *common.Message   `json:"error"`
	CreatedAt       int64             `json:"created_at"`
	StartedAt       int64             `json:"started_at"`
	Signals         common.RawMessage `json:"signals,omitempty"`
}

// storedSignals is the signals column: the readings with the verdict's
// decisive and abstain codes.
type storedSignals struct {
	quickcheck.Signals
	Decisive []string `json:"decisive"`
	Abstain  []string `json:"abstain"`
}

// storedMessage decodes a stored {"key","params"} message ("" → nil).
func storedMessage(text string) *common.Message {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var m common.Message
	if err := common.UnmarshalJsonStr(text, &m); err != nil || m.Key == "" {
		return common.NewMessage("Internal Server Error!")
	}
	return &m
}

// messageText encodes a console message for a text column.
func messageText(err error) string {
	message := consoleMessage(err)
	if message == nil {
		return ""
	}
	data, mErr := common.Marshal(message)
	if mErr != nil {
		return ""
	}
	return string(data)
}

// channelNames names the channels among ids (memory cache or one read).
func channelNames(ids []int) map[int]string {
	s := &consoleSnapshot{channels: map[int]*model.Channel{}}
	if err := s.loadChannels(ids); err != nil {
		return map[int]string{}
	}
	names := make(map[int]string, len(s.channels))
	for id, ch := range s.channels {
		names[id] = ch.Name
	}
	return names
}

// QuickCheckViewOf is the view of row; withSignals adds the readings.
func quickCheckViewOf(q *model.FpQuickCheck, channelName string, withSignals bool) QuickCheckView {
	v := QuickCheckView{QuickCheckBrief: quickCheckBrief(q), TargetId: q.TargetId, PublicName: q.PublicName, ChannelName: channelName,
		AuditGroup: q.AuditGroup, CheckSet: q.CheckSet, ClaimedFamily: q.ClaimedFamily, ClaimedModel: q.ClaimedModel,
		Decisive: []string{}, Abstain: []string{}, RequestsPlanned: q.RequestsPlanned, RequestsSent: q.RequestsSent, TokensUsed: q.TokensUsed,
		CostUsd: q.CostUsd, EstimateUsd: q.EstimateUsd, PriceBasis: q.PriceBasis, Error: storedMessage(q.Error),
		CreatedAt: q.CreatedAt, StartedAt: q.StartedAt}
	if q.Signals != "" {
		var stored storedSignals
		if err := common.UnmarshalJsonStr(q.Signals, &stored); err == nil {
			v.Decisive = append(v.Decisive, stored.Decisive...)
			v.Abstain = append(v.Abstain, stored.Abstain...)
		}
		if withSignals {
			v.Signals = common.RawMessage(q.Signals)
		}
	}
	return v
}

// ListQuickCheckViews pages through the checks (target 0 for all, status
// "" for all), newest first, without signals.
func ListQuickCheckViews(targetID int64, status string, start, num int) ([]QuickCheckView, int64, error) {
	rows, total, err := model.ListFpQuickChecks(model.FpQuickCheckFilter{TargetId: targetID, Status: status}, start, num)
	if err != nil {
		return nil, 0, err
	}
	var ids []int
	for _, q := range rows {
		if q.ChannelId > 0 {
			ids = append(ids, q.ChannelId)
		}
	}
	names := channelNames(ids)
	views := make([]QuickCheckView, len(rows))
	for i := range rows {
		views[i] = quickCheckViewOf(&rows[i], names[rows[i].ChannelId], false)
	}
	return views, total, nil
}

// GetQuickCheckView is one check with its signals; gorm.ErrRecordNotFound
// when id does not exist.
func GetQuickCheckView(id int64) (QuickCheckView, error) {
	q, err := model.GetFpQuickCheck(id)
	if err != nil {
		return QuickCheckView{}, err
	}
	name := ""
	if q.ChannelId > 0 {
		name = channelNames([]int{q.ChannelId})[q.ChannelId]
	}
	return quickCheckViewOf(q, name, true), nil
}

// QuickCheckChannelBrief is a channel-path brief with its channel name.
type QuickCheckChannelBrief struct {
	QuickCheckBrief
	ChannelName string `json:"channel_name"`
}

// QuickCheckActive is a pending or running check.
type QuickCheckActive struct {
	Id          int64  `json:"id"`
	Path        string `json:"path"`
	ChannelId   int    `json:"channel_id"`
	Status      string `json:"status"`
	TriggerKind string `json:"trigger_kind"`
	ScheduledAt int64  `json:"scheduled_at"`
}

// QuickChecksOfTarget is the latest quick checks of one target.
type QuickChecksOfTarget struct {
	TargetId   int64                    `json:"target_id"`
	PublicName string                   `json:"public_name"`
	Site       *QuickCheckBrief         `json:"site"`
	Channels   []QuickCheckChannelBrief `json:"channels"`
	Active     []QuickCheckActive       `json:"active"`
}

var latestQuickChecksCache consoleCache[[]QuickChecksOfTarget]

// LatestQuickChecks lists per target the newest finished check per path
// and channel of the last 30 days and the pending or running ones: three
// statements whatever the volume (rows of deleted targets left out),
// cached 5 seconds unless fresh.
func LatestQuickChecks(now int64, fresh bool) ([]QuickChecksOfTarget, error) {
	if !fresh {
		if out, ok := latestQuickChecksCache.get(now); ok && now-latestQuickChecksCache.at < quickCheckLatestTTL {
			return slices.Clone(out), nil
		}
	}
	ids, err := model.ListLatestFpQuickCheckIDs(now - quickCheckLatestDays*budgetDaySeconds)
	if err != nil {
		return nil, err
	}
	latest, err := model.ListFpQuickChecksBrief(ids)
	if err != nil {
		return nil, err
	}
	active, err := model.ListActiveFpQuickChecks()
	if err != nil {
		return nil, err
	}
	targets, err := model.ListFpAuditTargets(false)
	if err != nil {
		return nil, err
	}
	byTarget := map[int64]*QuickChecksOfTarget{}
	var order []int64
	for _, t := range targets {
		byTarget[t.Id] = &QuickChecksOfTarget{TargetId: t.Id, PublicName: t.PublicName, Channels: []QuickCheckChannelBrief{}, Active: []QuickCheckActive{}}
	}
	var channelIDs []int
	for _, q := range append(slices.Clone(latest), active...) {
		if q.ChannelId > 0 {
			channelIDs = append(channelIDs, q.ChannelId)
		}
	}
	names := channelNames(channelIDs)
	seen := map[int64]bool{}
	touch := func(id int64) *QuickChecksOfTarget {
		entry := byTarget[id]
		if entry != nil && !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
		return entry
	}
	for i := range latest {
		q := &latest[i]
		entry := touch(q.TargetId)
		if entry == nil {
			continue
		}
		brief := quickCheckBrief(q)
		if q.Path == model.FpQuickCheckPathSite {
			entry.Site = &brief
			continue
		}
		entry.Channels = append(entry.Channels, QuickCheckChannelBrief{QuickCheckBrief: brief, ChannelName: names[q.ChannelId]})
	}
	for _, q := range active {
		if entry := touch(q.TargetId); entry != nil {
			entry.Active = append(entry.Active, QuickCheckActive{Id: q.Id, Path: q.Path, ChannelId: q.ChannelId, Status: q.Status,
				TriggerKind: q.TriggerKind, ScheduledAt: q.ScheduledAt})
		}
	}
	slices.Sort(order)
	out := make([]QuickChecksOfTarget, 0, len(order))
	for _, id := range order {
		out = append(out, *byTarget[id])
	}
	latestQuickChecksCache.put(now, out)
	return slices.Clone(out), nil
}

// ---------------------------------------------------------------------------
// Estimate
// ---------------------------------------------------------------------------

// QuickCheckEstimateRequest is the body of POST /quick-checks/estimate.
// Exactly one of TargetIDs, Names (with AuditGroup) and Daily is used.
type QuickCheckEstimateRequest struct {
	TargetIDs  []int64  `json:"target_ids"`
	Names      []string `json:"names"`
	AuditGroup string   `json:"audit_group"`
	Path       string   `json:"path"`
	CheckSet   string   `json:"check_set"`
	Daily      bool     `json:"daily"`
}

// QuickCheckEstimateItem is the estimate of one name.
type QuickCheckEstimateItem struct {
	TargetId      int64   `json:"target_id"`
	PublicName    string  `json:"public_name"`
	ClaimedFamily string  `json:"claimed_family"`
	ClaimedModel  string  `json:"claimed_model"`
	Channels      int     `json:"channels"`
	RequestsMax   int     `json:"requests_max"`
	PriceBasis    string  `json:"price_basis"`
	PerCallUSD    float64 `json:"per_call_usd"`
	InputPerM     float64 `json:"input_per_m"`
	OutputPerM    float64 `json:"output_per_m"`
	EstimateUSD   float64 `json:"estimate_usd"`
	EstimateKnown bool    `json:"estimate_known"`
	// TypicalUSD is what a check usually costs: the relay padding last
	// observed and half the output caps (EstimateUSD is the worst case).
	TypicalUSD float64 `json:"typical_usd"`
	Skip       string  `json:"skip"`

	group      string
	channelIDs []int
	tokens     int64
	claim      quickcheck.Claim
	price      SitePrice
	padding    int
	// quickOn: the target is in the regular quick checks.
	quickOn bool
}

// QuickCheckBudgetView is today's quick pool against its caps.
type QuickCheckBudgetView struct {
	Unit             string  `json:"unit"`
	CapUSD           float64 `json:"cap_usd"`
	CapTokens        int64   `json:"cap_tokens"`
	SpentTodayUSD    float64 `json:"spent_today_usd"`
	ReservedTodayUSD float64 `json:"reserved_today_usd"`
	SpentTodayTokens int64   `json:"spent_today_tokens"`
}

// QuickCheckAccountView is the audit account's balance against the site
// path's total.
type QuickCheckAccountView struct {
	Group      string  `json:"group"`
	BalanceUSD float64 `json:"balance_usd"`
	Covers     bool    `json:"covers"`
}

// QuickCheckEstimate is the answer of POST /quick-checks/estimate.
type QuickCheckEstimate struct {
	Items             []QuickCheckEstimateItem `json:"items"`
	TotalRequestsMax  int                      `json:"total_requests_max"`
	TotalUSD          float64                  `json:"total_usd"`
	UnknownPriceNames int                      `json:"unknown_price_names"`
	Budget            QuickCheckBudgetView     `json:"budget"`
	FitsToday         bool                     `json:"fits_today"`
	RaiseCapToUSD     float64                  `json:"raise_cap_to_usd"`
	AuditAccount      *QuickCheckAccountView   `json:"audit_account"`
	OverCapNames      int                      `json:"over_cap_names"`
	// The daily plan (daily estimates only): the names planned today, the
	// re-checks among them, and how many days a round of the others takes
	// as a full day plans it (dailyQuickPlan).
	PlannedNames int `json:"planned_names"`
	RecheckNames int `json:"recheck_names"`
	CycleDays    int `json:"cycle_days"`

	// fitsUSD and fitsTokens say which cap of pool quick FitsToday failed;
	// spent and reserved are today's pool, unknownTokens the worst-case
	// tokens of the items without a price (the only ones the token cap
	// bounds).
	fitsUSD         bool
	fitsTokens      bool
	spent, reserved Amount
	unknownTokens   int64
	path            quickcheck.Path
	set             quickcheck.Set
	plan            quickPlan
}

// quickCheckPath maps the request's path ("site" or "channels").
func quickCheckPath(path string) (quickcheck.Path, bool) {
	switch path {
	case "", "site":
		return quickcheck.PathSite, true
	case "channels", "channel":
		return quickcheck.PathChannel, true
	}
	return "", false
}

func quickCheckSet(set string, s *operation_setting.FingerprintSetting) (quickcheck.Set, bool) {
	switch set {
	case "":
		return quickcheck.Set(s.QuickCheckSet), true
	case operation_setting.FingerprintQuickCheckSetLite, operation_setting.FingerprintQuickCheckSetStandard:
		return quickcheck.Set(set), true
	}
	return "", false
}

// errQuickCheckInvalid is the refusal of a malformed estimate or start.
var errQuickCheckInvalid = common.NewMessage("Invalid parameters")

// quickTokenPrice is the USD of tokens at a per-million price.
func quickTokenPrice(tokens int64, perM float64) float64 {
	return float64(tokens) * perM / 1e6
}

// quickPaddingAllowance is the relay padding a reservation allows for per
// request: a manual check max(8000, 1.2 × the padding last observed); a
// scheduled one 1.5 × it (at least 1000) once one was observed, else 8000.
func quickPaddingAllowance(last int, scheduled bool) int {
	if scheduled && last > 0 {
		return max(quickScheduledPaddingFloor, int(math.Ceil(quickScheduledPaddingFactor*float64(last))))
	}
	return max(quickCheckPaddingFloor, int(math.Ceil(quickCheckPaddingFactor*float64(last))))
}

// quickCheckCost is the cost of one check (one channel) of claim when every
// planned probe carries padding tokens of relay padding and answers
// outShare of its output cap: requests, tokens and USD. Per call: requests
// × the call price; unknown: tokens only. With the padding allowance and an
// outShare of 1 it is the worst case a check reserves.
func quickCheckCost(name string, claim quickcheck.Claim, set quickcheck.Set, path quickcheck.Path, price SitePrice, padding int, outShare float64) (requests int, tokens int64, usd float64) {
	plan := quickcheck.Plan(claim, set, path)
	var in, out int64
	for _, id := range plan {
		p := quickcheck.ProbeOf(id)
		in += int64(tokenkit.Estimate(name, p.Prompt) + padding)
		out += int64(math.Ceil(float64(p.WorstOutput) * outShare))
	}
	tokens = in + out
	switch price.Basis {
	case SitePricePerCall:
		usd = float64(len(plan)) * price.PerCallUSD
	case SitePriceTokens:
		usd = quickTokenPrice(in, price.InputPerM) + quickTokenPrice(out, price.OutputPerM)
	}
	return len(plan), tokens, usd
}

// lastPaddings is the relay padding the newest finished check of each of
// targetIDs observed (ref_tokens minus the reference prompt's own
// estimate). Only the rows of those targets are read: their signals are
// the large column.
func lastPaddings(now int64, targetIDs []int64) (map[int64]int, error) {
	if len(targetIDs) == 0 {
		return map[int64]int{}, nil
	}
	ids, err := model.ListLatestFpQuickCheckIDs(now-quickCheckLatestDays*budgetDaySeconds, targetIDs...)
	if err != nil || len(ids) == 0 {
		return map[int64]int{}, err
	}
	rows, err := model.ListFpQuickCheckSignals(ids)
	if err != nil {
		return nil, err
	}
	refPrompt := quickcheck.ProbeOf(quickcheck.ProbeSymbolExact).Prompt
	paddings := map[int64]int{}
	for _, q := range rows {
		var stored storedSignals
		if q.Signals == "" || common.UnmarshalJsonStr(q.Signals, &stored) != nil || stored.Tokenizer == nil || stored.Tokenizer.RefTokens <= 0 {
			continue
		}
		padding := stored.Tokenizer.RefTokens - tokenkit.Estimate("", refPrompt)
		paddings[q.TargetId] = max(paddings[q.TargetId], padding)
	}
	return paddings, nil
}

// quickChannels are the channels a check of a name may use, in routing
// order, and the upstream model each maps the name to.
type quickChannels struct {
	ids       []int
	upstreams []string
}

// quickCheckChannelsOf lists the quickChannels of every name in group: one
// Deps.ChannelCandidatesMany call and one channel read for all the names,
// so an estimate of hundreds of names stays a few statements.
func quickCheckChannelsOf(group string, names []string) (map[string]quickChannels, error) {
	out := make(map[string]quickChannels, len(names))
	if len(names) == 0 {
		return out, nil
	}
	candidates, err := CurrentDeps().channelCandidatesOf(group, names)
	if err != nil {
		return nil, err
	}
	ordered := make(map[string][]ChannelCandidate, len(candidates))
	var all []int
	for name, list := range candidates {
		ordered[name] = orderChannelCandidates(list)
		for _, c := range ordered[name] {
			all = append(all, c.ID)
		}
	}
	slices.Sort(all)
	s := &consoleSnapshot{channels: map[int]*model.Channel{}}
	if err := s.loadChannels(slices.Compact(all)); err != nil {
		return nil, err
	}
	for _, name := range names {
		var channels quickChannels
		for _, c := range ordered[name] {
			ch := s.channels[c.ID]
			if ch == nil {
				continue
			}
			upstream, _ := mappedUpstreamModel(ch.GetModelMapping(), name)
			channels.ids = append(channels.ids, c.ID)
			channels.upstreams = append(channels.upstreams, upstream)
		}
		out[name] = channels
	}
	return out, nil
}

// quickSubject is a name an estimate covers.
type quickSubject struct {
	targetID int64
	name     string
	group    string
	quickOn  bool
}

// quickActiveKey is a target and path with a pending or running check.
type quickActiveKey struct {
	targetID int64
	path     string
}

// EstimateQuickChecks estimates the checks of the request at now. A daily
// estimate covers the names in the regular quick checks and the names a
// re-check is owed (a pending review, a mismatch, a strong reading written
// before the reading column), judges each by its own claim, skips what a
// scheduled check could not vouch for (an alias, an unsupported claim, a
// decorated name mapped to another identity), could not price or could
// never be admitted, and runs the day's selection (quickPlan) under the
// daily budget.
func EstimateQuickChecks(req QuickCheckEstimateRequest, now int64) (QuickCheckEstimate, error) {
	s := operation_setting.GetFingerprintSetting()
	deps := CurrentDeps()
	path, ok := quickCheckPath(req.Path)
	if !ok {
		return QuickCheckEstimate{}, errQuickCheckInvalid
	}
	set, ok := quickCheckSet(req.CheckSet, s)
	if req.Daily {
		set, ok, path = quickcheck.Set(s.QuickCheckSet), true, quickcheck.PathSite
	}
	used := 0
	for _, on := range []bool{len(req.TargetIDs) > 0, len(req.Names) > 0, req.Daily} {
		if on {
			used++
		}
	}
	if !ok || used != 1 || len(req.TargetIDs) > quickCheckMaxNames || len(req.Names) > quickCheckMaxNames || len(req.AuditGroup) > 64 {
		return QuickCheckEstimate{}, errQuickCheckInvalid
	}
	est := QuickCheckEstimate{Items: []QuickCheckEstimateItem{}, path: path, set: set}

	var subjects []quickSubject
	var histories map[string]*quickHistory
	switch {
	case req.Daily:
		targets, err := model.ListFpAuditTargets(false)
		if err != nil {
			return est, err
		}
		if histories, err = quickHistories(now, targets, s); err != nil {
			return est, err
		}
		windowStart := now - int64(s.QuickCheckFreshDays)*secondsPerDay
		for _, t := range targets {
			h := histories[t.PublicName]
			owed := h.state.State == judge.StatePendingReview || h.state.State == judge.StateInconsistent
			if n := len(h.rows); n > 0 && h.rows[n-1].legacyStrong && h.rows[n-1].at >= windowStart {
				owed = true
			}
			if t.QuickCheck || owed {
				subjects = append(subjects, quickSubject{t.Id, t.PublicName, auditGroup(&t), t.QuickCheck})
			}
		}
	case len(req.TargetIDs) > 0:
		targets, err := model.ListFpAuditTargets(false)
		if err != nil {
			return est, err
		}
		byID := make(map[int64]*model.FpAuditTarget, len(targets))
		for i := range targets {
			byID[targets[i].Id] = &targets[i]
		}
		seen := map[int64]bool{}
		for _, id := range req.TargetIDs {
			t := byID[id]
			if t == nil {
				return est, common.NewMessage("Audit target {{id}} was not found", map[string]any{"id": id})
			}
			if !seen[id] {
				seen[id] = true
				subjects = append(subjects, quickSubject{id, t.PublicName, auditGroup(t), t.QuickCheck})
			}
		}
	default:
		for _, name := range model.TrimFpNames(req.Names) {
			subjects = append(subjects, quickSubject{0, name, cmp.Or(strings.TrimSpace(req.AuditGroup), auditDefaultGroup), false})
		}
	}

	var targetIDs []int64
	byGroup := map[string][]string{}
	inGroup := map[string]map[string]bool{}
	for _, sub := range subjects {
		if sub.targetID > 0 {
			targetIDs = append(targetIDs, sub.targetID)
		}
		if TargetNameValid(sub.name) && !inGroup[sub.group][sub.name] {
			if inGroup[sub.group] == nil {
				inGroup[sub.group] = map[string]bool{}
			}
			inGroup[sub.group][sub.name] = true
			byGroup[sub.group] = append(byGroup[sub.group], sub.name)
		}
	}
	paddings, err := lastPaddings(now, targetIDs)
	if err != nil {
		return est, err
	}
	activeChecks, err := model.ListActiveFpQuickChecks()
	if err != nil {
		return est, err
	}
	activeOf := map[quickActiveKey][]int{}
	for _, q := range activeChecks {
		key := quickActiveKey{q.TargetId, q.Path}
		activeOf[key] = append(activeOf[key], q.ChannelId)
	}
	accounts, err := model.ListActiveFpAuditAccountsTx(model.DB)
	if err != nil {
		return est, err
	}
	accountOf := map[string]*model.FpAuditAccount{}
	for i := range accounts {
		accountOf[accounts[i].AccountGroup] = &accounts[i]
	}
	// The channels of every name, one lookup per audit group.
	channelsOf := map[string]map[string]quickChannels{}
	for group, names := range byGroup {
		if channelsOf[group], err = quickCheckChannelsOf(group, names); err != nil {
			return est, err
		}
	}
	_, e2eErr := ResolveE2ETarget(s, deps)
	caps := CurrentBudgetCaps(s)

	for _, sub := range subjects {
		item := QuickCheckEstimateItem{TargetId: sub.targetID, PublicName: sub.name, group: sub.group, padding: paddings[sub.targetID], quickOn: sub.quickOn}
		if !TargetNameValid(sub.name) {
			item.Skip = QuickSkipNameInvalid
			est.Items = append(est.Items, item)
			continue
		}
		channels := channelsOf[sub.group][sub.name]
		ids := channels.ids
		qc := quickClaimOf(sub.name, channels.upstreams)
		item.claim = qc.claim
		item.ClaimedFamily, item.ClaimedModel = qc.claim.Family, qc.claim.Model
		nameReal, _ := RealModelOf(sub.name, nil)
		kind := quickNameKindOf(nameReal)
		if item.price, err = deps.sitePrice(sub.name, sub.group, accountOf[sub.group]); err != nil {
			return est, err
		}
		item.PriceBasis, item.PerCallUSD = item.price.Basis, item.price.PerCallUSD
		item.InputPerM, item.OutputPerM = item.price.InputPerM, item.price.OutputPerM
		if path == quickcheck.PathChannel {
			item.channelIDs = ids[:min(len(ids), s.QuickCheckMaxChannels)]
		} else if len(ids) > 0 {
			item.channelIDs = []int{0}
		}
		item.Channels = len(item.channelIDs)
		requests, tokens, usd := quickCheckCost(sub.name, item.claim, set, path, item.price, quickPaddingAllowance(item.padding, req.Daily), 1)
		_, _, typical := quickCheckCost(sub.name, item.claim, set, path, item.price, item.padding, 0.5)
		item.RequestsMax = requests * item.Channels
		item.tokens = tokens * int64(item.Channels)
		item.EstimateUSD = usd * float64(item.Channels)
		item.TypicalUSD = typical * float64(item.Channels)
		item.EstimateKnown = item.price.Basis != SitePriceUnknown
		switch {
		case req.Daily && kind == quickNameAlias:
			item.Skip = QuickSkipAliasName
		case req.Daily && (kind == quickNameOtherVendor || !item.claim.Supported()):
			item.Skip = QuickSkipNotSupported
		case req.Daily && qc.mappingDiffers && !qc.accusable:
			item.Skip = QuickSkipMappingDiffers
		case len(ids) == 0:
			item.Skip = QuickSkipNoChannel
		case path == quickcheck.PathSite && accountOf[sub.group] == nil:
			item.Skip = QuickSkipNoAuditAccount
		case path == quickcheck.PathSite && e2eErr != nil:
			item.Skip = QuickSkipE2ENotConfigured
		case req.Daily && !item.EstimateKnown:
			item.Skip = QuickSkipPriceUnknown
		case req.Daily && caps.Quick.USD > 0 && item.EstimateUSD > caps.Quick.USD+1e-9:
			// Admission reserves this worst case (the same padding allowance
			// and claim): it never fits an empty day, and no padding is
			// observed while the check never runs.
			item.Skip = QuickSkipOverDailyCap
		}
		if item.Skip == "" && sub.targetID > 0 {
			active := activeOf[quickActiveKey{sub.targetID, string(path)}]
			if path == quickcheck.PathSite && len(active) > 0 || slices.ContainsFunc(item.channelIDs, func(id int) bool { return slices.Contains(active, id) }) {
				item.Skip = QuickSkipAlreadyQueued
			}
		}
		est.Items = append(est.Items, item)
	}

	// The audit accounts of the site path: a check the account cannot pay
	// would spend its requests for nothing (the site answers "quota
	// insufficient"), so it is skipped before the totals are summed.
	if path == quickcheck.PathSite && len(est.Items) > 0 {
		siteUSD := map[string]float64{}
		for _, item := range est.Items {
			if item.Skip == "" {
				siteUSD[item.group] += item.EstimateUSD
			}
		}
		groups := []string{est.Items[0].group}
		for group := range siteUSD {
			if !slices.Contains(groups, group) {
				groups = append(groups, group)
			}
		}
		for _, group := range groups {
			view := &QuickCheckAccountView{Group: group}
			if account := accountOf[group]; account != nil {
				user, err := model.GetUserById(account.UserId, false)
				if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					return est, err
				}
				if user != nil {
					view.BalanceUSD = float64(user.Quota) / common.QuotaPerUnit
				}
			}
			view.Covers = view.BalanceUSD+1e-9 >= siteUSD[group]
			if est.AuditAccount == nil {
				est.AuditAccount = view
			}
			if view.Covers {
				continue
			}
			for i := range est.Items {
				if est.Items[i].Skip == "" && est.Items[i].group == group && est.Items[i].EstimateUSD > view.BalanceUSD {
					est.Items[i].Skip = QuickSkipAccountBalanceLow
				}
			}
		}
	}

	// Totals of the runnable items. The token cap bounds only the checks
	// whose price is unknown (quickPoolCap), so only their tokens count
	// against it, as only theirs are in the pool's token counters
	// (quickPoolAmount).
	var unknownTokens int64
	for _, item := range est.Items {
		if item.Skip != "" {
			continue
		}
		est.TotalRequestsMax += item.RequestsMax
		est.TotalUSD += item.EstimateUSD
		if !item.EstimateKnown {
			est.UnknownPriceNames++
			unknownTokens += item.tokens
		}
	}
	day := BudgetDayStart(now)
	days, err := model.ListFpBudgetDays(day, day)
	if err != nil {
		return est, err
	}
	spent, reserved := Amount{}, Amount{}
	if i := slices.IndexFunc(days, func(d model.FpBudgetDay) bool { return d.Pool == model.FpBudgetPoolQuick }); i >= 0 {
		spent, reserved = Amount{days[i].SpentTokens, days[i].SpentUsd}, Amount{days[i].ReservedTokens, days[i].ReservedUsd}
	}
	est.Budget = QuickCheckBudgetView{Unit: caps.Unit, CapUSD: caps.Quick.USD, CapTokens: caps.Quick.Tokens,
		SpentTodayUSD: spent.USD, ReservedTodayUSD: reserved.USD, SpentTodayTokens: spent.Tokens}
	if req.Daily {
		// A full day on its own, against an empty pool.
		spent, reserved = Amount{}, Amount{}
	}
	est.spent, est.reserved, est.unknownTokens = spent, reserved, unknownTokens
	est.fitsUSD = fits(Amount{USD: spent.USD}, Amount{USD: reserved.USD}, Amount{USD: est.TotalUSD}, Amount{USD: caps.Quick.USD}, 1)
	est.fitsTokens = unknownTokens == 0 ||
		fits(Amount{Tokens: spent.Tokens}, Amount{Tokens: reserved.Tokens}, Amount{Tokens: unknownTokens}, Amount{Tokens: caps.Quick.Tokens}, 1)
	est.FitsToday = est.fitsUSD && est.fitsTokens
	if !est.fitsUSD {
		// Raising the USD cap helps only when the USD cap is what binds.
		est.RaiseCapToUSD = math.Ceil((spent.USD + reserved.USD + est.TotalUSD) * 1.3)
	}
	if req.Daily {
		if est.plan, err = dailyQuickPlan(&est, histories, caps.Quick.USD, now); err != nil {
			return est, err
		}
		est.PlannedNames, est.RecheckNames, est.CycleDays = len(est.plan.picked), est.plan.rechecks, est.plan.cycleDays
		est.OverCapNames = est.plan.overCap
	}
	return est, nil
}

// quickPoolCap is the cap of pool quick that a check priced on basis must
// fit. The token cap is there for the checks whose price is unknown: a
// priced check is bounded by the USD cap alone, because its worst case
// counts the relay padding allowance on every request (about 100,000
// tokens for a lite check), so under the token cap a day would admit only
// a few priced checks whatever the USD cap allows. Without a USD cap (never
// the case for a validated setting) both caps apply.
func quickPoolCap(caps BudgetCaps, basis string) Amount {
	if basis == SitePriceUnknown || caps.Quick.USD <= 0 {
		return caps.Quick
	}
	return Amount{USD: caps.Quick.USD}
}

// quickPoolAmount is the part of a check's amount that pool quick reserves
// and books: a priced check's USD, an unpriced check's tokens (it costs 0
// USD). The pool's token counters so hold only the tokens of unpriced
// checks, the ones the token cap bounds; a priced check's tokens go to the
// quick_check line total alone.
func quickPoolAmount(basis string, a Amount) Amount {
	if basis == SitePriceUnknown {
		return Amount{Tokens: a.Tokens}
	}
	return Amount{USD: a.USD}
}

// quickBudgetRefusal is the refusal of a check or a start that pool quick
// cannot fit: in USD when the USD cap binds, else in tokens (only checks
// without a price count against the token cap).
func quickBudgetRefusal(limit, spent, reserved, needed Amount) error {
	if !fits(Amount{USD: spent.USD}, Amount{USD: reserved.USD}, Amount{USD: needed.USD}, Amount{USD: limit.USD}, 1) {
		return common.NewMessage(errQuickBudget.Key, map[string]any{
			"left":   strconv.FormatFloat(max(limit.USD-spent.USD-reserved.USD, 0), 'f', 2, 64),
			"needed": strconv.FormatFloat(needed.USD, 'f', 2, 64)})
	}
	return common.NewMessage(errQuickTokenBudget.Key, map[string]any{
		"left":   max(limit.Tokens-spent.Tokens-reserved.Tokens, 0),
		"needed": needed.Tokens})
}

// quickSkipMessages are the refusals of a start left with nothing to
// check, by its commonest skip reason: the console's own labels of those
// reasons, so the owner reads a sentence instead of a code.
var quickSkipMessages = map[string]string{
	QuickSkipNoAuditAccount:    "No audit account",
	QuickSkipE2ENotConfigured:  "The site address is not set yet",
	QuickSkipAccountBalanceLow: "The audit account's balance is too low",
	QuickSkipNoChannel:         "No channel serves it",
	QuickSkipNameInvalid:       "The name is too long or has spaces, so it cannot be audited",
	QuickSkipAlreadyQueued:     "Already being checked",
	QuickSkipPriceUnknown:      "Cost cannot be estimated, so it is not checked automatically",
	QuickSkipAliasName:         "The name does not say which model it is",
	QuickSkipNotSupported:      "Quick checks do not support this model yet",
}

// errNothingToCheck is the refusal of a start whose items were all
// skipped, reason being the commonest skip reason (kept as a parameter).
func errNothingToCheck(reason string) error {
	return common.NewMessage(cmp.Or(quickSkipMessages[reason], "Nothing to check: {{reason}}"), map[string]any{"reason": reason})
}

// ---------------------------------------------------------------------------
// Start
// ---------------------------------------------------------------------------

// QuickCheckStartRequest is the body of POST /quick-checks.
type QuickCheckStartRequest struct {
	TargetIDs           []int64 `json:"target_ids"`
	Path                string  `json:"path"`
	CheckSet            string  `json:"check_set"`
	ConfirmUSD          float64 `json:"confirm_usd"`
	ConfirmUnknownPrice bool    `json:"confirm_unknown_price"`
}

// QuickCheckSkipped is an item a start left out.
type QuickCheckSkipped struct {
	TargetId int64  `json:"target_id"`
	Reason   string `json:"reason"`
}

// QuickCheckStartResult is what a start queued; Estimate is set on a
// refusal that the console shows (a changed estimate).
type QuickCheckStartResult struct {
	CheckIDs []int64             `json:"check_ids"`
	Skipped  []QuickCheckSkipped `json:"skipped"`
	Estimate *QuickCheckEstimate `json:"-"`
}

// StartQuickChecks recomputes the estimate and, when it still matches what
// root confirmed, fits today's pool and has runnable items, inserts one
// pending row per target (site path) or per channel, re-checking in the
// same transaction, under the lock of today's pool quick row (so two
// starts take turns), that no check of the same target, path and channel
// is active: one read of the targets' active checks, whatever the number
// of rows. The caller queues the task.
func StartQuickChecks(req QuickCheckStartRequest, userID int, now int64) (QuickCheckStartResult, error) {
	result := QuickCheckStartResult{CheckIDs: []int64{}, Skipped: []QuickCheckSkipped{}}
	if len(req.TargetIDs) == 0 || len(req.TargetIDs) > quickCheckMaxTargets || math.IsNaN(req.ConfirmUSD) || req.ConfirmUSD < 0 {
		return result, errQuickCheckInvalid
	}
	est, err := EstimateQuickChecks(QuickCheckEstimateRequest{TargetIDs: req.TargetIDs, Path: req.Path, CheckSet: req.CheckSet}, now)
	if err != nil {
		return result, err
	}
	result.Estimate = &est
	if est.TotalUSD > req.ConfirmUSD+quickCheckEstimateSlack {
		return result, common.NewMessage("The estimate changed to {{amount}} USD; confirm again",
			map[string]any{"amount": strconv.FormatFloat(est.TotalUSD, 'f', 2, 64)})
	}
	if est.UnknownPriceNames > 0 && !req.ConfirmUnknownPrice {
		return result, common.NewMessage("{{count}} names have no price estimate; confirm them explicitly", map[string]any{"count": est.UnknownPriceNames})
	}
	if !est.FitsToday {
		caps := CurrentBudgetCaps(operation_setting.GetFingerprintSetting())
		return result, quickBudgetRefusal(caps.Quick, est.spent, est.reserved, Amount{Tokens: est.unknownTokens, USD: est.TotalUSD})
	}
	var rows []model.FpQuickCheck
	reasons := map[string]int{}
	for _, item := range est.Items {
		if item.Skip != "" {
			result.Skipped = append(result.Skipped, QuickCheckSkipped{TargetId: item.TargetId, Reason: item.Skip})
			reasons[item.Skip]++
			continue
		}
		perRow := item.EstimateUSD / float64(max(len(item.channelIDs), 1))
		for _, channelID := range item.channelIDs {
			rows = append(rows, model.FpQuickCheck{TargetId: item.TargetId, PublicName: item.PublicName, Path: string(est.path),
				ChannelId: channelID, AuditGroup: item.group, CheckSet: string(est.set), TriggerKind: model.FpQuickCheckTriggerManual,
				Status: model.FpQuickCheckStatusPending, ScheduledAt: now, ClaimedFamily: item.ClaimedFamily, ClaimedModel: item.ClaimedModel,
				RequestsPlanned: item.RequestsMax / max(len(item.channelIDs), 1), EstimateUsd: perRow, PriceBasis: item.PriceBasis,
				EngineVersion: quickcheck.EngineVersion, CreatedBy: userID, CreatedAt: now})
		}
	}
	if len(rows) == 0 {
		reason := QuickSkipNoChannel
		best := 0
		for r, n := range reasons {
			if n > best || n == best && r < reason {
				reason, best = r, n
			}
		}
		return result, errNothingToCheck(reason)
	}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := model.LockFpBudgetDay(tx, BudgetDayStart(now), model.FpBudgetPoolQuick); err != nil {
			return err
		}
		var targetIDs []int64
		for _, row := range rows {
			if !slices.Contains(targetIDs, row.TargetId) {
				targetIDs = append(targetIDs, row.TargetId)
			}
		}
		active, err := model.ListActiveFpQuickChecksOfTargetsTx(tx, targetIDs)
		if err != nil {
			return err
		}
		var keep []model.FpQuickCheck
		for _, row := range rows {
			if slices.ContainsFunc(active, func(q model.FpQuickCheck) bool {
				return q.TargetId == row.TargetId && q.Path == row.Path && q.ChannelId == row.ChannelId
			}) {
				result.Skipped = append(result.Skipped, QuickCheckSkipped{TargetId: row.TargetId, Reason: QuickSkipAlreadyQueued})
				continue
			}
			keep = append(keep, row)
		}
		if err := model.CreateFpQuickChecksTx(tx, keep); err != nil {
			return err
		}
		for _, row := range keep {
			result.CheckIDs = append(result.CheckIDs, row.Id)
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	if len(result.CheckIDs) == 0 {
		return result, errNothingToCheck(QuickSkipAlreadyQueued)
	}
	resetQuickTaskCache()
	InvalidateConsoleCaches()
	return result, nil
}

// ---------------------------------------------------------------------------
// The task
// ---------------------------------------------------------------------------

// quickTaskCacheKey prefixes the cached answers of QuickCheckTaskEnabled;
// the key carries the two switches, so a saved setting is seen at once.
const quickTaskCacheKey = "enabled:quick_check"

func resetQuickTaskCache() {
	auditTaskCache.Lock()
	for key := range auditTaskCache.entries {
		if strings.HasPrefix(key, quickTaskCacheKey) {
			delete(auditTaskCache.entries, key)
		}
	}
	auditTaskCache.Unlock()
}

// QuickCheckTaskEnabled is Enabled() of the fingerprint_quick_check task:
// scheduled checks are on (the master switch and quick_check_enabled, with
// at least one site name), or work is left (pending or running checks,
// queued registrations), answered from a 60-second cache that console
// writes reset.
func QuickCheckTaskEnabled() bool {
	s := operation_setting.GetFingerprintSetting()
	scheduled := s.Enabled && s.QuickCheckEnabled
	now := CurrentDeps().Now().Unix()
	return cachedTaskAnswer(fmt.Sprintf("%s:%t", quickTaskCacheKey, scheduled), auditTaskEnabledTTL, now, func() (bool, error) {
		if scheduled {
			if has, err := model.HasFpAuditTargets(); err != nil || has {
				return has, err
			}
		}
		active, err := model.HasActiveFpQuickChecks()
		if err != nil || active {
			return active, err
		}
		return model.HasQueuedFpRegistrations()
	})
}

// QuickCheckTaskSummary is the result of one task run.
type QuickCheckTaskSummary struct {
	Swept    int   `json:"swept"`
	Planned  int   `json:"planned"`
	Ran      int   `json:"ran"`
	Deleted  int64 `json:"deleted"`
	Requeued int64 `json:"requeued"`
}

// RunQuickCheckTask is one run of the quick-check work (after the
// controller started a queued registration): the stale sweep, the daily
// plan (only while the master switch and scheduled quick checks are on),
// the due checks (three at a time, no new claim after four minutes), then
// retention.
func RunQuickCheckTask(ctx context.Context, now int64) (QuickCheckTaskSummary, error) {
	summary := QuickCheckTaskSummary{}
	s := operation_setting.GetFingerprintSetting()
	swept, err := sweepQuickChecks(now)
	if err != nil {
		return summary, err
	}
	summary.Swept = swept
	if s.Enabled && s.QuickCheckEnabled {
		if summary.Planned, err = planDailyQuickChecks(now); err != nil {
			common.SysError(common.LogText("fingerprint quick checks: the daily plan failed: %v", err))
		}
	}
	summary.Ran = runDueQuickChecks(ctx, now)
	// Rows are kept at least as long as a result stays valid.
	if summary.Deleted, err = model.DeleteFpQuickChecksBefore(now-int64(quickKeepDays(s))*budgetDaySeconds, 1000); err != nil {
		return summary, err
	}
	if _, err := model.DeleteEndedFpRegistrationQueueBefore(now - quickCheckQueueDropDays*budgetDaySeconds); err != nil {
		return summary, err
	}
	resetQuickTaskCache()
	return summary, nil
}

// sweepQuickChecks fails the running checks whose heartbeat stopped and
// settles every finished check that is not settled yet.
func sweepQuickChecks(now int64) (int, error) {
	stale, err := model.ListStaleRunningFpQuickChecks(now - quickCheckStaleAfter)
	if err != nil {
		return 0, err
	}
	for i := range stale {
		if err := failQuickCheckUnknownEnd(&stale[i], common.NewMessage(errQuickCheckStale.Key, map[string]any{"id": stale[i].Id}), now); err != nil {
			return 0, err
		}
	}
	unsettled, err := model.ListUnsettledFinishedFpQuickChecks(now-quickCheckStaleAfter, 200)
	if err != nil {
		return len(stale), err
	}
	for _, q := range unsettled {
		if err := settleQuickCheck(q.Id, now); err != nil {
			return len(stale), err
		}
	}
	if len(stale) > 0 {
		InvalidateConsoleCaches()
	}
	return len(stale), nil
}

// planDailyQuickChecks plans today's scheduled checks once per UTC day
// (dailyQuickPlan): the re-checks owed as confirm rows within the day's
// first two hours, at least quickRepeatMinGap after the finding they
// confirm, and the rotation as daily rows from the second to the twentieth
// hour, at seeded offsets. A day with no daily row gets a cancelled daily
// marker row, so it is planned once whatever it holds. The day's budget row
// lock serializes two planners. The first plan of an install sends root one
// notice with the daily cap.
func planDailyQuickChecks(now int64) (int, error) {
	day := BudgetDayStart(now)
	planned := false
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := model.LockFpBudgetDay(tx, day, model.FpBudgetPoolQuick); err != nil {
			return err
		}
		var err error
		planned, err = model.HasFpQuickChecksOfDayTx(tx, day, model.FpQuickCheckTriggerDaily)
		return err
	})
	if err != nil || planned {
		return 0, err
	}
	est, err := EstimateQuickChecks(QuickCheckEstimateRequest{Daily: true}, now)
	if err != nil {
		return 0, err
	}
	deps := CurrentDeps()
	var rows []model.FpQuickCheck
	daily := false
	for _, c := range est.plan.picked {
		item := est.Items[c.item]
		offsets := deps.NewRand("quick-check", strconv.FormatInt(day, 10), strconv.FormatInt(item.TargetId, 10))
		trigger, scheduledAt := model.FpQuickCheckTriggerConfirm, day+offsets.Int64N(quickRecheckWindow)
		switch c.tier {
		case quickTierPending:
			scheduledAt = max(scheduledAt, c.newestFinding+quickRepeatMinGap)
		case quickTierNever, quickTierRotation:
			trigger, scheduledAt, daily = model.FpQuickCheckTriggerDaily, day+quickRotationStart+offsets.Int64N(quickRotationWindow), true
		}
		rows = append(rows, model.FpQuickCheck{TargetId: item.TargetId, PublicName: item.PublicName, Path: model.FpQuickCheckPathSite,
			AuditGroup: item.group, CheckSet: string(est.set), TriggerKind: trigger, Status: model.FpQuickCheckStatusPending,
			ScheduledAt: scheduledAt, ClaimedFamily: item.ClaimedFamily, ClaimedModel: item.ClaimedModel, RequestsPlanned: item.RequestsMax,
			EstimateUsd: item.EstimateUSD, PriceBasis: item.PriceBasis, EngineVersion: quickcheck.EngineVersion, CreatedAt: now})
	}
	inserted := len(rows)
	if !daily {
		// A marker row keeps the day planned whatever it holds.
		rows = append(rows, model.FpQuickCheck{Path: model.FpQuickCheckPathSite, TriggerKind: model.FpQuickCheckTriggerDaily,
			Status: model.FpQuickCheckStatusCancelled, ScheduledAt: day, FinishedAt: now, Strength: quickcheck.StrengthNone,
			EngineVersion: quickcheck.EngineVersion, CreatedAt: now})
	}
	first := false
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := model.LockFpBudgetDay(tx, day, model.FpBudgetPoolQuick); err != nil {
			return err
		}
		again, err := model.HasFpQuickChecksOfDayTx(tx, day, model.FpQuickCheckTriggerDaily)
		if err != nil || again {
			inserted = 0
			return err
		}
		if inserted > 0 {
			scheduledBefore, err := model.HasScheduledFpQuickCheckTx(tx)
			if err != nil {
				return err
			}
			first = !scheduledBefore
		}
		return model.CreateFpQuickChecksTx(tx, rows)
	})
	if err != nil {
		return 0, err
	}
	if inserted > 0 {
		resetQuickTaskCache()
		InvalidateConsoleCaches()
		subjects := 0
		for _, item := range est.Items {
			if item.TargetId > 0 {
				subjects++
			}
		}
		common.SysLog(common.LogText("fingerprint quick checks: planned %d of %d names for today (%d re-checks); a full round takes about %d days",
			inserted, subjects, est.plan.rechecks, est.plan.cycleDays))
	}
	if first {
		capUSD := CurrentBudgetCaps(operation_setting.GetFingerprintSetting()).Quick.USD
		if _, err := NotifyRoot(NoticeQuickDailyStarted, "quick_checks", map[string]any{"Names": inserted,
			"USD": strconv.FormatFloat(capUSD, 'f', -1, 64)}); err != nil {
			common.SysError(common.LogText("fingerprint quick checks: cannot send the first-plan notice: %v", err))
		}
	}
	return inserted, nil
}

// runDueQuickChecks claims and runs due checks, three at a time and at most
// one site-path check per audit group, claiming no new row after four
// minutes; it waits for the checks in flight. Claims take turns, and a
// claim leaves out the site-path checks of the groups whose site-path check
// is running here, so a claimed row never waits for its group.
func runDueQuickChecks(ctx context.Context, now int64) int {
	deadline := time.Now().Add(quickCheckClaimWindow)
	var (
		mu   sync.Mutex
		busy = map[string]bool{}
		ran  int
		wg   sync.WaitGroup
	)
	for range quickCheckConcurrency {
		wg.Go(func() {
			for time.Now().Before(deadline) && ctx.Err() == nil {
				mu.Lock()
				busyGroups := make([]string, 0, len(busy))
				for group := range busy {
					busyGroups = append(busyGroups, group)
				}
				q, err := model.ClaimDueFpQuickCheck(max(now, CurrentDeps().Now().Unix()), busyGroups)
				site := err == nil && q != nil && q.Path == model.FpQuickCheckPathSite
				if site {
					busy[q.AuditGroup] = true
				}
				mu.Unlock()
				if err != nil {
					common.SysError(common.LogText("fingerprint quick checks: claim failed: %v", err))
					return
				}
				if q == nil {
					return
				}
				runQuickCheckRecovered(ctx, q)
				mu.Lock()
				if site {
					delete(busy, q.AuditGroup)
				}
				ran++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return ran
}

// runQuickCheckRecovered runs one claimed check; a panic ends only its row
// failed (the value's type is logged, never the value), booked as its
// runner stopped unexpectedly (failQuickCheckUnknownEnd), and settles it.
func runQuickCheckRecovered(ctx context.Context, q *model.FpQuickCheck) {
	defer func() {
		if r := recover(); r != nil {
			common.SysError(common.LogText("fingerprint quick check %d panicked: %T\n%s", q.Id, r, string(debug.Stack())))
			now := CurrentDeps().Now().Unix()
			row, err := model.GetFpQuickCheck(q.Id)
			if err != nil {
				row = q
			}
			if err := failQuickCheckUnknownEnd(row, errQuickCheckPanicked, now); err != nil {
				common.SysError(common.LogText("fingerprint quick check %d: cannot record its end: %v", q.Id, err))
			}
			if err := settleQuickCheck(q.Id, now); err != nil {
				common.SysError(common.LogText("fingerprint quick check %d: cannot settle: %v", q.Id, err))
			}
			InvalidateConsoleCaches()
		}
	}()
	if err := runQuickCheck(ctx, q); err != nil {
		common.SysError(common.LogText("fingerprint quick check %d failed: %v", q.Id, err))
	}
}

// failQuickCheckUnknownEnd ends a running check whose runner stopped
// without recording its end (a stopped heartbeat, a panic) failed with
// reason. What it sent after its last checkpoint is unknown, so it is
// booked at the larger of the spend that checkpoint recorded and its
// reservation, the most it was allowed to spend.
func failQuickCheckUnknownEnd(q *model.FpQuickCheck, reason error, now int64) error {
	_, err := model.FinishFpQuickCheck(q.Id, map[string]any{"status": model.FpQuickCheckStatusFailed, "finished_at": now,
		"strength": quickcheck.StrengthNone, "error": messageText(reason),
		"tokens_used": max(q.TokensUsed, q.ReservedTokens), "cost_usd": max(q.CostUsd, q.ReservedUsd)})
	return err
}

// quickRun is the state of one running check.
type quickRun struct {
	q        *model.FpQuickCheck
	executor ProbeExecutor
	price    SitePrice
	claim    quickcheck.Claim
	// quick is what the claim may say publicly (accusable, mapping).
	quick quickClaim
	path  quickcheck.Path
	set   quickcheck.Set

	// budgetMu serializes guardBudget and project, so requests finishing
	// together extend the reservation once, from its current amount.
	budgetMu sync.Mutex

	mu        sync.Mutex
	sent      int
	answered  int
	tokens    int64
	costUSD   float64
	reserved  Amount
	stopped   bool
	stopError error
	touched   int
	panicked  bool
}

// charge books one request that was sent, as usageCharge prices it: the
// reported usage, else the worst case whenever the upstream may have
// generated (a 2xx without usage, a 5xx, a request written but unanswered
// or cancelled), its output the probe's WorstOutput (a cap probe asks for
// far more than it can get). Per call, a request that may have generated
// costs the call price. On the site path an error new-api gave before any
// upstream call (quickSiteFree) costs nothing; its own 5xx after the
// upstream was called is booked like any other 5xx.
func (r *quickRun) charge(req ProbeRequest, p quickcheck.Probe, resp ProbeResponse, err error) {
	if r.path == quickcheck.PathSite && quickSiteFree(resp) {
		r.mu.Lock()
		r.sent++
		r.mu.Unlock()
		return
	}
	price := Price{InPerM: r.price.InputPerM, OutPerM: r.price.OutputPerM}
	c := usageCharge(req, resp, err, price)
	if c.Estimated {
		c.OutputTokens = int64(p.WorstOutput)
		c.USD = quickTokenPrice(c.InputTokens, price.InPerM) + quickTokenPrice(c.OutputTokens, price.OutPerM)
	}
	answered := resp.Status >= 200 && resp.Status < 300
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent++
	if answered {
		r.answered++
	}
	r.tokens += c.InputTokens + c.OutputTokens
	switch r.price.Basis {
	case SitePricePerCall:
		if answered || c.Estimated || c.InputTokens+c.OutputTokens > 0 {
			r.costUSD += r.price.PerCallUSD
		}
	case SitePriceTokens:
		r.costUSD += c.USD
	}
}

// quickGatewayError reports whether an answer is a non-2xx error new-api
// produced itself (error.type new_api_error).
func quickGatewayError(resp ProbeResponse) bool {
	return resp.Error != nil && resp.Error.Type == "new_api_error" && (resp.Status < 200 || resp.Status >= 300)
}

// quickSiteRefusal reports whether an answer on the site path is the site
// turning the request away itself before any upstream was called: new-api's
// own error with an authorization, quota or rate-limit status (an unfunded
// audit account, a limit), or a server status with one of
// quickPreUpstreamCodes (its overload guard's 503, no channel for the
// model). Such a check is a failure of the site, never a reading of the
// model, and costs nothing. new-api's other 5xx errors may come after an
// upstream call (do_request_failed once the request was written,
// bad_response_body and the other response codes after a 2xx,
// get_channel_failed when a retry finds no channel left; its Anthropic
// error shape carries no code at all): they are ordinary failed probes,
// booked at the worst case. new-api's own error about the request itself
// (400, 413, 422) stays an observation of the probe.
func quickSiteRefusal(resp ProbeResponse) bool {
	if !quickGatewayError(resp) {
		return false
	}
	switch resp.Status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	}
	return resp.Status >= 500 && slices.Contains(quickPreUpstreamCodes, resp.Error.Code)
}

// quickPreUpstreamCodes are the codes of new-api's own 5xx errors that it
// only gives before the relay calls any upstream: the overload guard
// (middleware/performance.go), no channel for the model at the first
// channel selection (service/channel_select.go) and the relay info built
// ahead of the channel loop (controller/relay.go).
var quickPreUpstreamCodes = []string{"system_cpu_overloaded", "system_memory_overloaded", "system_disk_overloaded",
	"model_not_found", "gen_relay_info_failed"}

// quickSiteFree reports whether an answer on the site path cost nothing:
// new-api's own error about the request itself (a non-2xx status below
// 500) or a refusal before any upstream call (quickSiteRefusal).
func quickSiteFree(resp ProbeResponse) bool {
	return quickGatewayError(resp) && (resp.Status < 500 || quickSiteRefusal(resp))
}

// stop marks the run stopped with err (the first stop wins).
func (r *quickRun) stop(err error) {
	r.mu.Lock()
	if !r.stopped {
		r.stopped, r.stopError = true, err
	}
	r.mu.Unlock()
}

func (r *quickRun) isStopped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped
}

// checkpoint writes the heartbeat with the spend so far and reads the
// status every fifth request (and before each active probe when force): a
// cancelled row stops.
func (r *quickRun) checkpoint(force bool) {
	r.mu.Lock()
	r.touched++
	due := force || r.touched%quickCheckTouchEvery == 0
	sent, tokens, cost := r.sent, r.tokens, r.costUSD
	r.mu.Unlock()
	if !due {
		return
	}
	status, err := model.TouchFpQuickCheck(r.q.Id, CurrentDeps().Now().Unix(), sent, tokens, cost)
	if err == nil && status != model.FpQuickCheckStatusRunning {
		r.stop(common.NewMessage("Cancelled"))
	}
}

// probeRequest maps a quickcheck probe onto a probe request.
func (r *quickRun) probeRequest(p quickcheck.Probe) ProbeRequest {
	req := ProbeRequest{Protocol: ProtocolOpenAIChat, Model: r.q.PublicName, Messages: []ProbeMessage{{Role: RoleUser, Content: p.Prompt}},
		MaxTokens: p.MaxTokens, Params: ParamsProfile{ReasoningEffort: p.Effort, Thinking: p.Thinking, Temperature: p.Temperature},
		Extra: p.Extra}
	if p.Anthropic {
		req.Protocol = ProtocolAnthropic
	}
	for _, tool := range p.Tools {
		req.Tools = append(req.Tools, ProbeTool{Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters})
	}
	if r.path == quickcheck.PathSite {
		req.Headers = p.Headers
	}
	return req
}

// send sends one probe and maps the answer; the call is nil when no usable
// answer came.
func (r *quickRun) send(ctx context.Context, p quickcheck.Probe) (*quickcheck.Call, bool) {
	if r.isStopped() || ctx.Err() != nil {
		return nil, true
	}
	timeout := cmp.Or(p.Timeout, quickCheckRequestTimeout)
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req := r.probeRequest(p)
	resp, ok, err := r.do(callCtx, req)
	if !ok {
		return nil, true
	}
	if err == nil || resp.RequestSent || resp.Status != 0 {
		r.charge(req, p, resp, err)
	}
	if r.path == quickcheck.PathSite && quickSiteRefusal(resp) {
		// The rest would be turned away too: the check stops and fails.
		r.stop(common.NewMessage(quickSiteRefusedKey, map[string]any{"status": resp.Status, "code": cmp.Or(resp.Error.Code, resp.Error.Type)}))
	}
	r.checkpoint(false)
	r.guardBudget()
	if resp.Status == 0 {
		return &quickcheck.Call{}, r.isStopped()
	}
	call := &quickcheck.Call{Status: resp.Status, OK: err == nil && resp.Status >= 200 && resp.Status < 300, Signatures: resp.Signatures,
		PromptTokens: resp.Usage.Input, CompletionTokens: resp.Usage.Output, ReasoningTokens: resp.Usage.Reasoning, UsageZeroed: resp.UsageZeroed}
	body := resp.Body
	if common.GetJsonType(body) == "object" {
		call.JSON = body
	} else if collapsed := quickcheck.CollapseSSE(string(body)); collapsed != nil {
		call.JSON = collapsed
	}
	if resp.Error != nil && resp.Error.Type == "new_api_error" {
		call.GatewayError = true
	}
	return call, r.isStopped()
}

// do sends one request; a panic of the executor (which may run in a
// worker goroutine, out of reach of the run's own recover) stops the run
// failed, its value never logged.
func (r *quickRun) do(ctx context.Context, req ProbeRequest) (resp ProbeResponse, ok bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			common.SysError(common.LogText("fingerprint quick check %d: a request panicked: %T\n%s", r.q.Id, v, string(debug.Stack())))
			r.mu.Lock()
			r.panicked = true
			r.mu.Unlock()
			r.stop(errQuickCheckPanicked)
			ok = false
		}
	}()
	resp, err = r.executor.Do(ctx, req)
	return resp, true, err
}

// guardBudget stops a check that spent its reservation (in pool terms,
// quickPoolAmount) and cannot extend it.
func (r *quickRun) guardBudget() {
	r.budgetMu.Lock()
	defer r.budgetMu.Unlock()
	r.mu.Lock()
	spent := quickPoolAmount(r.price.Basis, Amount{Tokens: r.tokens, USD: r.costUSD})
	reserved := r.reserved
	r.mu.Unlock()
	if spent.Tokens <= reserved.Tokens && spent.USD <= reserved.USD+1e-9 {
		return
	}
	if !r.extendReservation(Amount{Tokens: max(spent.Tokens-reserved.Tokens, 0), USD: max(spent.USD-reserved.USD, 0)}) {
		r.stop(errQuickCheckRelayPadding)
	}
}

// extendReservation adds chunk (in pool terms) to the row's reservation in
// pool quick when the pool fits it; the caller holds budgetMu.
func (r *quickRun) extendReservation(chunk Amount) bool {
	if chunk.IsZero() {
		return true
	}
	caps := CurrentBudgetCaps(operation_setting.GetFingerprintSetting())
	ok := false
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		pool, err := model.LockFpBudgetDay(tx, r.q.BudgetDay, model.FpBudgetPoolQuick)
		if err != nil {
			return err
		}
		if !fits(Amount{pool.SpentTokens, pool.SpentUsd}, Amount{pool.ReservedTokens, pool.ReservedUsd}, chunk, quickPoolCap(caps, r.price.Basis), 1) {
			return nil
		}
		pool.ReservedTokens += chunk.Tokens
		pool.ReservedUsd += chunk.USD
		pool.UpdatedAt = CurrentDeps().Now().Unix()
		if err := model.SaveFpBudgetDayTx(tx, pool); err != nil {
			return err
		}
		r.mu.Lock()
		r.reserved = r.reserved.Add(chunk)
		reserved := r.reserved
		r.mu.Unlock()
		ok = true
		return model.UpdateFpQuickCheckTx(tx, r.q.Id, map[string]any{"reserved_tokens": reserved.Tokens, "reserved_usd": reserved.USD})
	})
	return err == nil && ok
}

// admitQuickCheck reserves the row's worst case in pool quick (its part
// quickPoolAmount) under the cap of its price basis (quickPoolCap); false
// when the pool does not fit it (the row is then cancelled with budget) or
// when the row stopped running meanwhile (a cancel right after the claim:
// nothing is reserved).
func admitQuickCheck(q *model.FpQuickCheck, worst Amount, basis string, now int64) (bool, error) {
	caps := CurrentBudgetCaps(operation_setting.GetFingerprintSetting())
	limit := quickPoolCap(caps, basis)
	worst = quickPoolAmount(basis, worst)
	day := BudgetDayStart(now)
	admitted := false
	var refusal error
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		pool, err := model.LockFpBudgetDay(tx, day, model.FpBudgetPoolQuick)
		if err != nil {
			return err
		}
		spent, reserved := Amount{pool.SpentTokens, pool.SpentUsd}, Amount{pool.ReservedTokens, pool.ReservedUsd}
		if !fits(spent, reserved, worst, limit, 1) {
			refusal = quickBudgetRefusal(limit, spent, reserved, worst)
			return nil
		}
		running, err := model.ReserveFpQuickCheckTx(tx, q.Id, day, basis, worst.Tokens, worst.USD)
		if err != nil || !running {
			return err
		}
		pool.ReservedTokens += worst.Tokens
		pool.ReservedUsd += worst.USD
		pool.UpdatedAt = now
		if err := model.SaveFpBudgetDayTx(tx, pool); err != nil {
			return err
		}
		admitted = true
		q.BudgetDay, q.PriceBasis, q.ReservedTokens, q.ReservedUsd = day, basis, worst.Tokens, worst.USD
		return nil
	})
	if err != nil || admitted || refusal == nil {
		return admitted, err
	}
	signals, _ := common.Marshal(storedSignals{Abstain: []string{"budget"}, Decisive: []string{}})
	_, err = model.FinishFpQuickCheck(q.Id, map[string]any{"status": model.FpQuickCheckStatusCancelled, "finished_at": now,
		"strength": quickcheck.StrengthNone, "verdict": quickcheck.VerdictNoReading, "signals": string(signals),
		"error": messageText(refusal)})
	return false, err
}

// settleQuickCheck books a finished check once: the settled mark comes
// first, and the pool is booked only when this call set it, with the
// check's part quickPoolAmount (the line total gets all of its spend).
func settleQuickCheck(id, now int64) error {
	return model.DB.Transaction(func(tx *gorm.DB) error {
		var q model.FpQuickCheck
		if err := tx.First(&q, "id = ?", id).Error; err != nil {
			return err
		}
		if q.BudgetDay == 0 {
			_, err := model.SettleFpQuickCheckTx(tx, id, now)
			return err
		}
		settled, err := model.SettleFpQuickCheckTx(tx, id, now)
		if err != nil || !settled {
			return err
		}
		pool, err := model.LockFpBudgetDay(tx, q.BudgetDay, model.FpBudgetPoolQuick)
		if err != nil {
			return err
		}
		booked := quickPoolAmount(q.PriceBasis, Amount{Tokens: q.TokensUsed, USD: q.CostUsd})
		pool.ReservedTokens = max(pool.ReservedTokens-q.ReservedTokens, 0)
		pool.ReservedUsd = max(pool.ReservedUsd-q.ReservedUsd, 0)
		pool.SpentTokens += booked.Tokens
		pool.SpentUsd += booked.USD
		pool.Requests += int64(q.RequestsSent)
		totals := map[string]budgetLineTotal{}
		if pool.LineTotals != "" {
			if err := common.UnmarshalJsonStr(pool.LineTotals, &totals); err != nil {
				return fmt.Errorf("fingerprint: decode the line totals of budget day %d pool quick: %w", q.BudgetDay, err)
			}
		}
		line := totals[model.FpBudgetLineQuickCheck]
		line.Tokens += q.TokensUsed
		line.USD += q.CostUsd
		line.Requests += int64(q.RequestsSent)
		totals[model.FpBudgetLineQuickCheck] = line
		text, err := common.Marshal(totals)
		if err != nil {
			return err
		}
		pool.LineTotals = string(text)
		pool.UpdatedAt = now
		return model.SaveFpBudgetDayTx(tx, pool)
	})
}

// runQuickCheck runs one claimed check to its end.
func runQuickCheck(ctx context.Context, q *model.FpQuickCheck) error {
	deps := CurrentDeps()
	s := operation_setting.GetFingerprintSetting()
	now := deps.Now().Unix()
	ctx, cancel := context.WithTimeout(ctx, quickCheckWholeTimeout)
	defer cancel()
	fail := func(err error) error {
		end := deps.Now().Unix()
		if _, ferr := model.FinishFpQuickCheck(q.Id, map[string]any{"status": model.FpQuickCheckStatusFailed, "finished_at": end,
			"strength": quickcheck.StrengthNone, "error": messageText(err)}); ferr != nil {
			return ferr
		}
		InvalidateConsoleCaches()
		return settleQuickCheck(q.Id, end)
	}

	// A scheduled check planned before root turned scheduled checks (or the
	// master switch) off, or deleted the name, is cancelled instead of run;
	// a daily check also when the name left the regular checks. A re-check
	// is not cancelled for that: a live accusation keeps being re-checked.
	if q.TriggerKind == model.FpQuickCheckTriggerDaily || q.TriggerKind == model.FpQuickCheckTriggerConfirm {
		target, err := model.GetFpAuditTarget(q.TargetId)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fail(err)
		}
		if !s.Enabled || !s.QuickCheckEnabled || target == nil || q.TriggerKind == model.FpQuickCheckTriggerDaily && !target.QuickCheck {
			if _, err := model.FinishFpQuickCheck(q.Id, map[string]any{"status": model.FpQuickCheckStatusCancelled, "finished_at": now,
				"strength": quickcheck.StrengthNone, "error": messageText(common.NewMessage("Cancelled"))}); err != nil {
				return err
			}
			InvalidateConsoleCaches()
			return settleQuickCheck(q.Id, now)
		}
	}

	// The claim (quickClaimOf): the name's own, weighed against the mapping
	// of the name's channels on the site path, of that channel on the
	// channel path.
	channels, err := quickCheckChannelsOf(q.AuditGroup, []string{q.PublicName})
	if err != nil {
		return fail(err)
	}
	ids, upstreams := channels[q.PublicName].ids, channels[q.PublicName].upstreams
	if q.ChannelId > 0 {
		i := slices.Index(ids, q.ChannelId)
		if i < 0 {
			return fail(common.NewMessage("Channel {{id}} cannot be probed", map[string]any{"id": q.ChannelId}))
		}
		upstreams = upstreams[i : i+1]
	}
	qc := quickClaimOf(q.PublicName, upstreams)
	run := &quickRun{q: q, claim: qc.claim, quick: qc, path: quickcheck.Path(q.Path), set: quickcheck.Set(q.CheckSet)}
	// The price is the site's for the group's audit account, on both paths
	// (on the channel path a stand-in for what the upstream charges), as
	// the estimate priced it.
	account, err := model.GetActiveFpAuditAccount(q.AuditGroup)
	if err != nil {
		return fail(err)
	}
	if run.price, err = deps.sitePrice(q.PublicName, q.AuditGroup, account); err != nil {
		return fail(err)
	}

	// The executor of the path.
	switch run.path {
	case quickcheck.PathSite:
		if account == nil {
			return fail(common.NewMessage("No audit account for group {{group}}", map[string]any{"group": q.AuditGroup}))
		}
		executor, _, err := NewAuditAccountExecutor(account, s, deps, ClientProfiles(s)[0])
		if err != nil {
			return fail(err)
		}
		run.executor = executor
	default:
		executor, err := deps.NewChannelExecutor(q.ChannelId)
		if err != nil {
			return fail(err)
		}
		run.executor = executor
	}

	// Admission: the worst case of the plan, with the padding allowance (a
	// scheduled check: the padding it last observed).
	paddings, err := lastPaddings(now, []int64{q.TargetId})
	if err != nil {
		return fail(err)
	}
	scheduled := q.TriggerKind == model.FpQuickCheckTriggerDaily || q.TriggerKind == model.FpQuickCheckTriggerConfirm
	requests, tokens, usd := quickCheckCost(q.PublicName, run.claim, run.set, run.path, run.price,
		quickPaddingAllowance(paddings[q.TargetId], scheduled), 1)
	admitted, err := admitQuickCheck(q, Amount{Tokens: tokens, USD: usd}, run.price.Basis, now)
	if err != nil || !admitted {
		InvalidateConsoleCaches()
		return err
	}
	run.reserved = Amount{q.ReservedTokens, q.ReservedUsd}
	if err := model.UpdateFpQuickCheck(q.Id, map[string]any{"claimed_family": run.claim.Family, "claimed_model": run.claim.Model,
		"requests_planned": requests}); err != nil {
		return fail(err)
	}

	result, stopErr := run.execute(ctx)
	return run.finish(result, stopErr)
}

// execute sends the tokenizer probes (symbol_exact first, then three at a
// time, with the padding projection) and the active probes, and reads them.
func (r *quickRun) execute(ctx context.Context) (quickcheck.Result, error) {
	var tokInput *quickcheck.TokenizerInput
	plan := quickcheck.TokenizerPlan(r.claim, r.set)
	if len(plan) > 0 {
		tokInput = &quickcheck.TokenizerInput{Prompt: map[quickcheck.ProbeID]int{}}
		var mu sync.Mutex
		record := func(id quickcheck.ProbeID, call *quickcheck.Call) {
			mu.Lock()
			defer mu.Unlock()
			if call == nil || !call.OK {
				return
			}
			if call.UsageZeroed {
				tokInput.Zeroed = true
			}
			if call.PromptTokens != nil && *call.PromptTokens > 0 {
				tokInput.Prompt[id] = *call.PromptTokens
			}
		}
		ref, _ := r.send(ctx, quickcheck.ProbeOf(quickcheck.ProbeSymbolExact))
		record(quickcheck.ProbeSymbolExact, ref)
		refTokens := tokInput.Prompt[quickcheck.ProbeSymbolExact]
		if refTokens > 0 && !r.isStopped() {
			r.project(plan[1:], refTokens)
			sem := make(chan struct{}, quickCheckTokenParallel)
			var wg sync.WaitGroup
			for _, id := range plan[1:] {
				if r.isStopped() {
					break
				}
				sem <- struct{}{}
				wg.Go(func() {
					defer func() { <-sem }()
					call, _ := r.send(ctx, quickcheck.ProbeOf(id))
					record(id, call)
				})
			}
			wg.Wait()
		}
	}
	var active quickcheck.Active
	if !r.isStopped() && (tokInput == nil || tokInput.Prompt[quickcheck.ProbeSymbolExact] > 0) {
		active = quickcheck.CollectActive(ctx, r.claim, r.set, r.path, func(ctx context.Context, p quickcheck.Probe) (*quickcheck.Call, bool) {
			r.checkpoint(true)
			return r.send(ctx, p)
		})
	}
	r.mu.Lock()
	counts := quickcheck.RequestCounts{Planned: r.q.RequestsPlanned, Sent: r.sent, Answered: r.answered}
	r.mu.Unlock()
	result := quickcheck.Read(r.claim, r.set, r.path, r.q.PublicName, tokInput, active, counts)
	r.mu.Lock()
	defer r.mu.Unlock()
	return result, r.stopError
}

// project stops a check whose projected cost after symbol_exact exceeds
// its reservation (unless the pool extends it) or, for a manual check, 1.5
// times the estimate root confirmed: the relay pads every request.
func (r *quickRun) project(remaining []quickcheck.ProbeID, refTokens int) {
	if r.price.Basis != SitePriceTokens {
		return
	}
	refPrompt := quickcheck.ProbeOf(quickcheck.ProbeSymbolExact).Prompt
	padding := max(refTokens-tokenkit.Estimate(r.q.PublicName, refPrompt), 0)
	var in, out int64
	active := quickcheck.Plan(r.claim, r.set, r.path)[len(quickcheck.TokenizerPlan(r.claim, r.set)):]
	for _, id := range append(slices.Clone(remaining), active...) {
		p := quickcheck.ProbeOf(id)
		in += int64(tokenkit.Estimate(r.q.PublicName, p.Prompt) + padding)
		out += int64(p.WorstOutput)
	}
	projected := Amount{Tokens: in + out, USD: quickTokenPrice(in, r.price.InputPerM) + quickTokenPrice(out, r.price.OutputPerM)}
	r.budgetMu.Lock()
	defer r.budgetMu.Unlock()
	r.mu.Lock()
	total := Amount{Tokens: r.tokens, USD: r.costUSD}.Add(projected)
	reserved := r.reserved
	r.mu.Unlock()
	if r.q.TriggerKind == model.FpQuickCheckTriggerManual && r.q.EstimateUsd > 0 && total.USD > quickCheckManualOverrun*r.q.EstimateUsd {
		r.stop(errQuickCheckRelayPadding)
		return
	}
	pool := quickPoolAmount(r.price.Basis, total)
	if pool.Tokens > reserved.Tokens || pool.USD > reserved.USD+1e-9 {
		chunk := Amount{Tokens: max(pool.Tokens-reserved.Tokens, 0), USD: max(pool.USD-reserved.USD, 0)}
		if !r.extendReservation(chunk) {
			r.stop(errQuickCheckRelayPadding)
		}
	}
}

// finish stores the verdict, the reading (quickReadingFor, only for a
// succeeded check), the strength and the spend, and settles. A finding is
// strong only when it repeats an earlier accusable finding (the repeat
// rule). A succeeded site-path check moves the user page's list on.
func (r *quickRun) finish(result quickcheck.Result, stopErr error) error {
	deps := CurrentDeps()
	now := deps.Now().Unix()
	status := model.FpQuickCheckStatusSucceeded
	r.mu.Lock()
	panicked := r.panicked
	r.mu.Unlock()
	if stopErr != nil {
		status = model.FpQuickCheckStatusCancelled
		if panicked || isMessage(stopErr, quickSiteRefusedKey) {
			status = model.FpQuickCheckStatusFailed
		}
		if isMessage(stopErr, errQuickCheckRelayPadding.Key) && !slices.Contains(result.Abstain, "budget") {
			result.Abstain = append(result.Abstain, "budget")
		}
	}
	reading, accuseKey := "", ""
	strength := quickcheck.BaseStrength(result)
	if status != model.FpQuickCheckStatusSucceeded {
		strength = quickcheck.StrengthNone
	} else {
		reading, accuseKey = quickReadingFor(result, r.path, r.quick)
		if reading == model.FpQuickReadingMappingDiffers && !slices.Contains(result.Abstain, model.FpQuickReadingMappingDiffers) {
			result.Abstain = append(result.Abstain, model.FpQuickReadingMappingDiffers)
		}
		if reading == model.FpQuickReadingFinding {
			// A failed lookup leaves the finding weak: the spend is still
			// written and settled below.
			repeated, err := quickCheckRepeated(r.q, result.Verdict, accuseKey, now)
			if err != nil {
				common.SysError(common.LogText("fingerprint quick check %d: cannot read the earlier checks: %v", r.q.Id, err))
			}
			if repeated {
				strength = quickcheck.StrengthStrong
			}
		}
	}
	signals, err := common.Marshal(storedSignals{Signals: result.Signals, Decisive: result.Decisive, Abstain: result.Abstain})
	if err != nil {
		common.SysError(common.LogText("fingerprint quick check %d: cannot encode its signals: %v", r.q.Id, err))
	}
	r.mu.Lock()
	fields := map[string]any{"status": status, "finished_at": now, "verdict": result.Verdict, "detected_family": result.DetectedFamily,
		"detected_model": result.DetectedModel, "strength": strength, "reading": reading, "accuse_key": accuseKey, "signals": string(signals),
		"requests_sent": r.sent, "tokens_used": r.tokens, "cost_usd": r.costUSD, "error": ""}
	r.mu.Unlock()
	if stopErr != nil {
		fields["error"] = messageText(stopErr)
	}
	finished, err := model.FinishFpQuickCheck(r.q.Id, fields)
	if err != nil {
		return err
	}
	if !finished {
		// Root cancelled the check meanwhile: it stays cancelled, with what
		// it read and spent, and says nothing publicly.
		delete(fields, "status")
		delete(fields, "finished_at")
		fields["strength"], fields["error"] = quickcheck.StrengthNone, messageText(common.NewMessage("Cancelled"))
		fields["reading"], fields["accuse_key"] = "", ""
		if err := model.UpdateFpQuickCheck(r.q.Id, fields); err != nil {
			return err
		}
	}
	if err := settleQuickCheck(r.q.Id, now); err != nil {
		return err
	}
	if finished && status == model.FpQuickCheckStatusSucceeded && r.path == quickcheck.PathSite {
		RefreshPublicModelSummaries()
		if reading == model.FpQuickReadingFinding {
			// Best effort: the public state comes from the rows, not from
			// the notice.
			kind := NoticeQuickFinding
			if strength == quickcheck.StrengthStrong {
				kind = NoticeQuickConfirmed
			}
			if _, err := NotifyRoot(kind, "quick:"+r.q.PublicName, map[string]any{"Model": r.q.PublicName,
				"Detected": cmp.Or(result.DetectedModel, result.DetectedFamily)}); err != nil {
				common.SysError(common.LogText("fingerprint quick check %d: cannot send the finding notice: %v", r.q.Id, err))
			}
		}
	}
	InvalidateConsoleCaches()
	return nil
}

func isMessage(err error, key string) bool {
	var message *common.Message
	return errors.As(err, &message) && message.Key == key
}

// quickCheckRepeated reports whether an earlier finding of the same target
// on the same path (and, on the channel path, the same channel) repeats this
// one: succeeded, read as a finding with the same verdict and accuse key,
// finished on an earlier UTC day within quickCheckStrongDays and at least
// quickRepeatMinGap before now. Rows written before the reading column
// never qualify. Keys compare exactly.
func quickCheckRepeated(q *model.FpQuickCheck, verdict, key string, now int64) (bool, error) {
	today := BudgetDayStart(now)
	rows := []model.FpQuickCheck{}
	query := model.DB.Select("id", "accuse_key").
		Where("target_id = ? AND path = ? AND status = ? AND reading = ? AND verdict = ? AND finished_at >= ? AND finished_at < ? AND finished_at <= ?",
			q.TargetId, q.Path, model.FpQuickCheckStatusSucceeded, model.FpQuickReadingFinding, verdict,
			today-quickCheckStrongDays*budgetDaySeconds, today, now-quickRepeatMinGap)
	if q.Path == model.FpQuickCheckPathChannel {
		query = query.Where("channel_id = ?", q.ChannelId)
	}
	if err := query.Find(&rows).Error; err != nil {
		return false, err
	}
	return slices.ContainsFunc(rows, func(row model.FpQuickCheck) bool { return row.AccuseKey == key }), nil
}

// CancelQuickCheck cancels a pending or running check; false when it had
// already ended. A running check stops before its next request.
func CancelQuickCheck(id int64) (bool, error) {
	now := CurrentDeps().Now().Unix()
	if _, err := model.GetFpQuickCheck(id); err != nil {
		return false, err
	}
	cancelled, pending, err := model.CancelFpQuickCheck(id, now)
	if err != nil || !cancelled {
		return cancelled, err
	}
	// A check cancelled before its claim holds no reservation and is
	// settled now; a running one is settled by its runner once it sees the
	// cancel (or by the sweep), with what it spent. Which of the two it was
	// comes from the conditional update, not from an earlier read, so a
	// claim in between never leaves a reservation unsettled.
	if pending {
		if err := settleQuickCheck(id, now); err != nil {
			return true, err
		}
	}
	InvalidateConsoleCaches()
	resetQuickTaskCache()
	return true, nil
}
