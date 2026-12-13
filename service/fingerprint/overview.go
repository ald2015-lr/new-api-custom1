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
	"context"
	"errors"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/quickcheck"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// The admin read views of the HTTP surface (ds §4.1, dp §11.2): the system
// overview, the passive summary and a reference's token framing. They only
// read: no lock, no write, no upstream call.

// Warning codes of the overview; the console translates them (phase 3).
const (
	OverviewWarningLogNotInitialized     = "log_not_initialized"
	OverviewWarningMethodWithoutAudit    = "method_without_audit_suite"
	OverviewWarningE2EBaseURLMissing     = "e2e_base_url_missing"
	OverviewWarningNoAuditAccount        = "no_audit_account"
	OverviewWarningBaselineStale         = "baseline_stale"
	OverviewWarningFillersNotConfigured  = "fillers_not_configured"
	OverviewWarningAnchorOverdue         = "anchor_overdue"
	OverviewWarningLineupReviewPending   = "lineup_review_pending"
	OverviewWarningRootNoticeUnreachable = "root_notice_unreachable"
	// OverviewWarningReferenceUnpriced: the caps are in USD and the
	// baseline reference of an enabled audit target has no list price on a
	// side or was deleted (referenceUnpriced).
	OverviewWarningReferenceUnpriced = "reference_unpriced"
	// OverviewWarningIntervalNeedsMethod: audit_interval_days or an
	// enabled target asks for N ≥ 2, but the active method version has no
	// interval rule, so audits stay daily (auditIntervalDays).
	OverviewWarningIntervalNeedsMethod = "interval_needs_method"
	// OverviewWarningRelayPublicLog: public_log_enabled is on and an
	// enabled target is marked relay. Anyone can then read the state_change
	// and audit entries of the relay names, whatever the user summary
	// withholds.
	OverviewWarningRelayPublicLog = "relay_targets_in_public_log"
	// OverviewWarningTargetNameInvalid: an enabled target is audited on the
	// Gemini path with a public name that cannot be sent there, so its
	// audits are skipped (AuditGateNameInvalidForProtocol).
	OverviewWarningTargetNameInvalid = "target_name_invalid_for_protocol"
	// OverviewWarningRestrictedNamesPublicLog: public_log_enabled is on and
	// an enabled target keyed by its site name has a name that some user
	// group does not serve. The log names the model key of every audit, so
	// anyone can read that name and its verdicts, though the user summary
	// hides it from users who cannot call it through the target's group.
	OverviewWarningRestrictedNamesPublicLog = "restricted_names_in_public_log"
	// Quick checks (the default audit). quick_daily_off_master: names wait
	// for scheduled quick checks but the master switch is off;
	// quick_daily_off_quick: the master switch is on but
	// quick_check_enabled is off; quick_cycle_too_long: a round of the
	// names takes longer than results stay valid (or none fits a day) and
	// the daily budget is what limits it; quick_cycle_capacity: a round
	// takes longer than results stay valid because the audit groups cannot
	// run more checks a day (their mean check duration and backlog), not
	// because of the budget; quick_account_low: the
	// default group's audit account holds less than three days of the quick
	// cap; quick_price_unknown: a name in the regular checks has no known
	// price (never scheduled); quick_mapping_differs: a name's newest site
	// reading of the last 7 days found its channels mapping it to another
	// model, or a decorated name in the regular checks is mapped to a model
	// of another identity (never scheduled); names_not_audited: a name has no check running (a name only
	// waiting for its baseline with quick checks off included);
	// deep_off_inconsistent: a mismatch confirmed by deep comparison is
	// still shown while deep comparison is off.
	OverviewWarningQuickDailyOffMaster = "quick_daily_off_master"
	OverviewWarningQuickDailyOffQuick  = "quick_daily_off_quick"
	OverviewWarningQuickCycleTooLong   = "quick_cycle_too_long"
	OverviewWarningQuickCycleCapacity  = "quick_cycle_capacity"
	OverviewWarningQuickAccountLow     = "quick_account_low"
	OverviewWarningQuickPriceUnknown   = "quick_price_unknown"
	OverviewWarningQuickMappingDiffers = "quick_mapping_differs"
	OverviewWarningNamesNotAudited     = "names_not_audited"
	OverviewWarningDeepOffInconsistent = "deep_off_inconsistent"
	quickAccountLowDays                = 3
	quickCoverageCheckedDays           = 7
)

// Values of AdminOverview.Fillers.
const (
	OverviewFillersNotConfigured = "not_configured"
	OverviewFillersConfigured    = "configured"
)

// AdminOverview is the system overview of GET /api/fingerprints/admin/status
// (ds §4.1). It names no channel and no group.
type AdminOverview struct {
	Enabled          bool            `json:"enabled"`
	PublicLogEnabled bool            `json:"public_log_enabled"`
	Method           OverviewMethod  `json:"method"`
	Log              OverviewLog     `json:"log"`
	E2E              OverviewE2E     `json:"e2e"`
	Targets          OverviewTargets `json:"targets"`
	// BudgetUnit is budget_unit: usd or tokens.
	BudgetUnit           string            `json:"budget_unit"`
	BudgetToday          []OverviewBudget  `json:"budget_today"`
	Queues               OverviewQueues    `json:"queues"`
	Baselines            OverviewBaselines `json:"baselines"`
	LineupReviewsPending int               `json:"lineup_reviews_pending"`
	// Fillers is "configured" while filler_source is corpus and an active
	// filler corpus (the pinned one, when one is) has items left;
	// FillerItemsLeft counts those items.
	Fillers         string   `json:"fillers"`
	FillerItemsLeft int      `json:"filler_items_left"`
	Warnings        []string `json:"warnings"`
	// QuickCheck is the quick-check switch, set and queue; RegistrationQueue
	// the confirmed registrations waiting their turn and those dropped in
	// the last 7 days; Setup what the first-time setup still lacks.
	QuickCheck        OverviewQuickCheck        `json:"quick_check"`
	RegistrationQueue OverviewRegistrationQueue `json:"registration_queue"`
	Setup             OverviewSetup             `json:"setup"`
	// PublicCounts and PublicBasis count the listed names of the user page
	// per public state and per basis; QuickCoverage is how far the quick
	// checks reach.
	PublicCounts  map[string]int        `json:"public_counts"`
	PublicBasis   map[string]int        `json:"public_basis"`
	QuickCoverage OverviewQuickCoverage `json:"quick_coverage"`
}

// OverviewQuickCoverage is the reach of the quick checks: the names in the
// regular checks a quick check can vouch for (Eligible) and those it cannot
// (Unsupported, Alias), the eligible names never checked and out of date,
// the eligible names checked and their checks of the last 7 days, today's
// planned checks, and how many days a round of the eligible names takes
// under the daily budget and the audit groups' capacity (the daily plan's
// own cycle, as a full day plans it; 0 while scheduled checks cannot run or
// a day's plan picks none of them).
type OverviewQuickCoverage struct {
	Eligible     int   `json:"eligible"`
	Unsupported  int   `json:"unsupported"`
	Alias        int   `json:"alias"`
	NeverChecked int   `json:"never_checked"`
	Stale        int   `json:"stale"`
	Checked7d    int   `json:"checked_7d"`
	Checks7d     int   `json:"checks_7d"`
	PlannedToday int64 `json:"planned_today"`
	CycleDays    int   `json:"cycle_days"`
	FreshDays    int   `json:"fresh_days"`
}

// OverviewQuickCheck is the scheduled quick-check switch and set, the
// checks waiting or running, how long a result stays valid and the daily
// USD cap.
type OverviewQuickCheck struct {
	Enabled        bool    `json:"enabled"`
	CheckSet       string  `json:"check_set"`
	Pending        int64   `json:"pending"`
	Running        int64   `json:"running"`
	FreshDays      int     `json:"fresh_days"`
	DailyUSDBudget float64 `json:"daily_usd_budget"`
}

// OverviewRegistrationQueue counts the queued (or starting) registrations
// and those dropped in the last 7 days because their estimate changed.
type OverviewRegistrationQueue struct {
	Queued          int64 `json:"queued"`
	DroppedRecently int64 `json:"dropped_recently"`
}

// OverviewSetup is the setup summary (see SetupStatus).
type OverviewSetup struct {
	NextStep     string `json:"next_step"`
	QuickReady   bool   `json:"quick_ready"`
	AuditReady   bool   `json:"audit_ready"`
	DeepNextStep string `json:"deep_next_step"`
	DeepNeeded   bool   `json:"deep_needed"`
}

// OverviewMethod is the active method version ("" for none).
type OverviewMethod struct {
	ActiveVersion string `json:"active_version"`
	HasAuditSuite bool   `json:"has_audit_suite"`
}

// OverviewLog is the transparency log: its size, its newest checkpoint and
// its newest confirmed anchor of any kind (0 for none).
type OverviewLog struct {
	Initialized           bool  `json:"initialized"`
	TreeSize              int64 `json:"tree_size"`
	LatestCheckpointAt    int64 `json:"latest_checkpoint_at"`
	LastConfirmedAnchorAt int64 `json:"last_confirmed_anchor_at"`
}

// OverviewE2E is where end-to-end audits go: whether the e2e_base_url
// setting holds a valid base URL, the network policy of the resolved
// target ("" when nothing resolves), and whether a lab origin overrides
// the base URL.
type OverviewE2E struct {
	BaseURLConfigured bool   `json:"base_url_configured"`
	Policy            string `json:"policy"`
	LabOverrideActive bool   `json:"lab_override_active"`
}

// OverviewTargets counts the targets with deep comparison on (Enabled) and
// those of them whose audit group has no active audit account.
type OverviewTargets struct {
	Enabled              int `json:"enabled"`
	WithoutActiveAccount int `json:"without_active_account"`
	// PendingEnable counts the targets saved before their baseline was
	// ready; ReadyToEnable those of them whose checks pass now.
	PendingEnable int `json:"pending_enable"`
	ReadyToEnable int `json:"ready_to_enable"`
	// Total counts every target; QuickOn those in the regular quick checks;
	// DeepWaiting those whose deep comparison waits for a baseline;
	// Unaudited those with no check running (neither quick checks nor deep
	// comparison on; waiting for a baseline does not count as a check).
	Total       int `json:"total"`
	QuickOn     int `json:"quick_on"`
	DeepWaiting int `json:"deep_waiting"`
	Unaudited   int `json:"unaudited"`
}

// OverviewBudget is today's ledger of one budget pool with its caps in
// force (0 = not capped).
type OverviewBudget struct {
	Pool              string  `json:"pool"`
	CapTokens         int64   `json:"cap_tokens"`
	CapUSD            float64 `json:"cap_usd"`
	ReservedTokens    int64   `json:"reserved_tokens"`
	ReservedUSD       float64 `json:"reserved_usd"`
	SpentTokens       int64   `json:"spent_tokens"`
	SpentUSD          float64 `json:"spent_usd"`
	Requests          int64   `json:"requests"`
	EstimatedRequests int64   `json:"estimated_requests"`
}

// OverviewQueues counts the audit runs that have not ended.
type OverviewQueues struct {
	E2EPending    int64 `json:"e2e_pending"`
	E2ERunning    int64 `json:"e2e_running"`
	ConfirmActive int64 `json:"confirm_active"`
	ChannelActive int64 `json:"channel_active"`
	DriftActive   int64 `json:"drift_active"`
}

// OverviewBaselines counts the baselines audits may use.
type OverviewBaselines struct {
	Active int `json:"active"`
	Stale  int `json:"stale"`
}

// overviewBudgetPools are the pools the overview lists, in this order.
var overviewBudgetPools = []string{model.FpBudgetPoolE2E, model.FpBudgetPoolReference, model.FpBudgetPoolRegistration, model.FpBudgetPoolQuick}

// BuildAdminOverview reads the system overview at now (ds §4.1): the
// settings, the active method, the log, the end-to-end target, the audit
// targets and their accounts, today's budget, the run queues, the baseline
// counts and the LINEUP batches awaiting review, with a warning code for
// each condition that keeps audits from running as configured, the
// quick-check and registration queues and the setup summary. It only reads,
// in a number of statements that does not depend on the number of targets,
// and is cached for 10 seconds (BuildAdminOverviewAt with fresh recomputes).
func BuildAdminOverview(ctx context.Context, now int64) (AdminOverview, error) {
	return BuildAdminOverviewAt(ctx, now, false)
}

// BuildAdminOverviewAt is BuildAdminOverview; fresh bypasses the cache.
func BuildAdminOverviewAt(ctx context.Context, now int64, fresh bool) (AdminOverview, error) {
	if !fresh {
		if o, ok := overviewCache.get(now); ok {
			return o, nil
		}
	}
	o, err := buildAdminOverview(ctx, now)
	if err != nil {
		return o, err
	}
	overviewCache.put(now, o)
	return o, nil
}

func buildAdminOverview(ctx context.Context, now int64) (AdminOverview, error) {
	s := operation_setting.GetFingerprintSetting()
	deps := CurrentDeps()
	o := AdminOverview{Enabled: s.Enabled, PublicLogEnabled: s.PublicLogEnabled, BudgetToday: []OverviewBudget{},
		Fillers: OverviewFillersNotConfigured, Warnings: []string{},
		PublicCounts: map[string]int{judge.StateConsistent: 0, judge.StateInconsistent: 0, judge.StatePendingReview: 0,
			judge.StateInsufficient: 0, PublicStateNotAudited: 0, PublicStateRelay: 0},
		PublicBasis: map[string]int{PublicBasisDeep: 0, PublicBasisQuick: 0}}

	version, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return o, err
	}
	hasInterval := false
	if version != nil {
		o.Method.ActiveVersion = version.Version
		def, err := LoadMethodDefinition(version)
		if err != nil {
			return o, err
		}
		o.Method.HasAuditSuite = def.Suite.Audit != nil
		hasInterval = def.Suite.Audit != nil && def.Suite.Audit.Interval != nil
	}

	// The log. The anchors are overdue by the anchor task's rule: the newest
	// confirmed Rekor anchor, or the log's creation when there is none, is
	// more than 36 hours old.
	anchorOverdue := false
	state, err := model.GetFpLogState(model.DB)
	if err != nil {
		return o, err
	}
	if state != nil {
		o.Log.Initialized, o.Log.TreeSize = true, state.TreeSize
		checkpoint, err := model.GetLatestFpCheckpoint()
		if err != nil {
			return o, err
		}
		if checkpoint != nil {
			o.Log.LatestCheckpointAt = checkpoint.CreatedAt
		}
		since := state.CreatedAt
		for _, kind := range []string{model.FpAnchorKindRekor, model.FpAnchorKindOTS} {
			anchor, err := model.GetLatestConfirmedFpAnchor(kind)
			if err != nil {
				return o, err
			}
			if anchor == nil {
				continue
			}
			o.Log.LastConfirmedAnchorAt = max(o.Log.LastConfirmedAnchorAt, anchor.ConfirmedAt)
			if kind == model.FpAnchorKindRekor {
				since = anchor.ConfirmedAt
			}
		}
		anchorOverdue = now-since > anchorOverdueAfter
	}

	// The end-to-end target: the base URL setting itself, and the policy
	// audits use (a lab origin overrides the setting).
	o.E2E.BaseURLConfigured = s.E2EBaseURL != "" && operation_setting.ValidateFingerprintE2EBaseURL(s.E2EBaseURL) == nil
	o.E2E.LabOverrideActive = deps.E2ELabOrigin != ""
	if target, err := ResolveE2ETarget(s, deps); err == nil {
		o.E2E.Policy = string(target.Policy)
	}

	snapshot, err := loadConsoleSnapshot(model.DB, now, consoleSnapshotOptions{})
	if err != nil {
		return o, err
	}
	var targets []model.FpAuditTarget
	quickNoAccount := false
	unaudited := map[int64]bool{}
	for i := range snapshot.targets {
		t := &snapshot.targets[i]
		o.Targets.Total++
		if t.QuickCheck {
			o.Targets.QuickOn++
			quickNoAccount = quickNoAccount || snapshot.accounts[auditGroup(t)] == nil
		}
		// No check runs: a name only waiting for its baseline with quick
		// checks off is not checked (nor listed) until the baseline is
		// ready, so it counts too. A paused name (listed only through a
		// live accusation) is taken off again below: users see it.
		if !t.QuickCheck && !t.Enabled {
			o.Targets.Unaudited++
			unaudited[t.Id] = true
		}
		if t.Enabled {
			targets = append(targets, *t)
			continue
		}
		if t.PendingEnable {
			o.Targets.PendingEnable++
			if snapshot.readiness(t) == nil {
				o.Targets.ReadyToEnable++
			}
		}
	}
	o.Targets.Enabled = len(targets)
	o.Targets.DeepWaiting = o.Targets.PendingEnable
	deepNames := o.Targets.Enabled + o.Targets.PendingEnable
	unpriced, everyNDays := false, s.AuditIntervalDays >= 2
	relayTargets, nameInvalid := false, false
	for i := range targets {
		everyNDays = everyNDays || targets[i].AuditIntervalDays >= 2
		relayTargets = relayTargets || targets[i].Relay
		if snapshot.accounts[auditGroup(&targets[i])] == nil {
			o.Targets.WithoutActiveAccount++
		}
		baseline, data := snapshot.baseline(targets[i].BaselineKey())
		nameInvalid = nameInvalid || baseline != nil && nameInvalidForProtocol(&targets[i], data)
		if baseline != nil && !unpriced {
			price := Price{Basis: PriceBasisReferenceList}
			if ref := snapshot.refs[baseline.ReferenceId]; ref != nil {
				price.InPerM, price.OutPerM = ref.PriceInputPerM, ref.PriceOutputPerM
			}
			unpriced = referenceUnpriced(s, price)
		}
	}
	if err := ctx.Err(); err != nil {
		return o, err
	}

	// A public log names every audited model key; a target keyed by its
	// site name puts that name there.
	restrictedInLog := false
	if s.PublicLogEnabled {
		var names, groups []string
		for i := range targets {
			if targets[i].ModelKey == targets[i].PublicName {
				names = append(names, targets[i].PublicName)
			}
		}
		// The "auto" group routes through the others and serves nothing.
		for group := range setting.GetUserUsableGroupsCopy() {
			if group != "auto" {
				groups = append(groups, group)
			}
		}
		missing, err := model.ListFpModelsNotServedByEveryGroup(names, groups)
		if err != nil {
			return o, err
		}
		restrictedInLog = len(missing) > 0
	}

	// Today's ledger of every pool, with the caps in force.
	day := BudgetDayStart(now)
	days, err := model.ListFpBudgetDays(day, day)
	if err != nil {
		return o, err
	}
	caps := CurrentBudgetCaps(s)
	o.BudgetUnit = caps.Unit
	for _, pool := range overviewBudgetPools {
		b := OverviewBudget{Pool: pool}
		switch pool {
		case model.FpBudgetPoolE2E:
			b.CapTokens, b.CapUSD = caps.E2E.Tokens, caps.E2E.USD
		case model.FpBudgetPoolReference:
			b.CapTokens, b.CapUSD = caps.Reference.Tokens, caps.Reference.USD
		case model.FpBudgetPoolQuick:
			b.CapTokens, b.CapUSD = caps.Quick.Tokens, caps.Quick.USD
		}
		if i := slices.IndexFunc(days, func(d model.FpBudgetDay) bool { return d.Pool == pool }); i >= 0 {
			d := days[i]
			b.ReservedTokens, b.ReservedUSD, b.SpentTokens, b.SpentUSD = d.ReservedTokens, d.ReservedUsd, d.SpentTokens, d.SpentUsd
			b.Requests, b.EstimatedRequests = d.Requests, d.EstimatedRequests
		}
		o.BudgetToday = append(o.BudgetToday, b)
	}

	// The audit runs that have not ended.
	pending, running := model.FpRunStatusPending, model.FpRunStatusRunning
	counts, err := model.CountFpRunsByKindStatus(
		[]string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel, model.FpRunKindDrift},
		[]string{pending, running})
	if err != nil {
		return o, err
	}
	o.Queues = OverviewQueues{
		E2EPending:    counts[model.FpRunKindE2E][pending],
		E2ERunning:    counts[model.FpRunKindE2E][running],
		ConfirmActive: counts[model.FpRunKindConfirm][pending] + counts[model.FpRunKindConfirm][running],
		ChannelActive: counts[model.FpRunKindChannel][pending] + counts[model.FpRunKindChannel][running],
		DriftActive:   counts[model.FpRunKindDrift][pending] + counts[model.FpRunKindDrift][running],
	}

	baselineCounts, err := model.CountFpBaselinesByStatus([]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return o, err
	}
	o.Baselines.Active = int(baselineCounts[model.FpBaselineStatusActive])
	o.Baselines.Stale = int(baselineCounts[model.FpBaselineStatusStale])

	// The quick checks waiting or running, and the registration queue.
	o.QuickCheck.Enabled, o.QuickCheck.CheckSet = s.QuickCheckEnabled, s.QuickCheckSet
	o.QuickCheck.FreshDays, o.QuickCheck.DailyUSDBudget = s.QuickCheckFreshDays, s.QuickCheckDailyUSDBudget
	quickCounts, err := model.CountFpQuickChecksByStatus([]string{model.FpQuickCheckStatusPending, model.FpQuickCheckStatusRunning})
	if err != nil {
		return o, err
	}
	o.QuickCheck.Pending, o.QuickCheck.Running = quickCounts[model.FpQuickCheckStatusPending], quickCounts[model.FpQuickCheckStatusRunning]
	queueCounts, err := model.CountFpRegistrationQueue(now - registrationQueueDroppedDays*budgetDaySeconds)
	if err != nil {
		return o, err
	}
	o.RegistrationQueue.Queued = queueCounts[model.FpRegQueueQueued] + queueCounts[model.FpRegQueueStarting]
	o.RegistrationQueue.DroppedRecently = queueCounts[model.FpRegQueueDropped]

	if o.FillerItemsLeft, err = fillerItemsLeft(s.FillerCorpusVersion); err != nil {
		return o, err
	}
	if s.FillerSource == operation_setting.FingerprintFillerSourceCorpus && o.FillerItemsLeft > 0 {
		o.Fillers = OverviewFillersConfigured
	}

	drafts, err := model.ListFpProbeBatchesByStatus(model.FpBatchStatusDraft, 0)
	if err != nil {
		return o, err
	}
	for _, b := range drafts {
		if b.Layer == LayerLineup && b.ReviewedAt <= 0 {
			o.LineupReviewsPending++
		}
	}

	if err := ctx.Err(); err != nil {
		return o, err
	}
	reachable, err := rootNoticesReachable()
	if err != nil {
		return o, err
	}
	setup, err := setupSummaryOf(s, deps, snapshot.accounts[auditDefaultGroup], o.Method, o.Log.Initialized, deepNames > 0)
	if err != nil {
		return o, err
	}
	o.Setup = OverviewSetup{NextStep: setup.NextStep, QuickReady: setup.QuickReady, AuditReady: setup.AuditReady,
		DeepNextStep: setup.DeepNextStep, DeepNeeded: setup.DeepNeeded}

	// The user page as users see it.
	list, err := PublicModelSummaries(now)
	if err != nil {
		return o, err
	}
	deepOffInconsistent := false
	for _, item := range list.Items {
		if item.Paused && unaudited[item.TargetId] {
			// Every check is off, but a live accusation keeps it on the
			// user page: users do see it. (Only a name the fresh read
			// counted: the list may be up to two minutes old.)
			o.Targets.Unaudited--
		}
		o.PublicCounts[item.State]++
		if item.Basis != "" {
			o.PublicBasis[item.Basis]++
		}
		deepOffInconsistent = deepOffInconsistent || item.Basis == PublicBasisDeep && !item.Deep && item.State == judge.StateInconsistent
	}

	// The reach of the quick checks.
	histories, err := quickHistories(now, snapshot.targets, s)
	if err != nil {
		return o, err
	}
	checked, err := model.CountFpQuickReadingsByNameSince(now - quickCoverageCheckedDays*budgetDaySeconds)
	if err != nil {
		return o, err
	}
	if o.QuickCoverage.PlannedToday, err = model.CountFpQuickChecksPlannedOfDay(day); err != nil {
		return o, err
	}
	o.QuickCoverage.FreshDays = s.QuickCheckFreshDays
	// The decorated names in the regular checks (their own claim is not an
	// exact model) whose channels map them to a recognised model of another
	// identity: the daily plan skips them (QuickSkipMappingDiffers), so they
	// are not counted as eligible and root is told before any check ran.
	// One channel lookup per audit group, for those names only.
	decorated := map[string][]string{}
	decoratedSeen := map[[2]string]bool{}
	for i := range snapshot.targets {
		t := &snapshot.targets[i]
		h := histories[t.PublicName]
		key := [2]string{auditGroup(t), t.PublicName}
		if !t.QuickCheck || h.kind != quickNameSupported || quickcheck.NewClaim(h.nameReal).Exact() || decoratedSeen[key] {
			continue
		}
		decoratedSeen[key] = true
		decorated[key[0]] = append(decorated[key[0]], t.PublicName)
	}
	mappedAway := map[[2]string]bool{}
	for group, names := range decorated {
		channels, err := quickCheckChannelsOf(group, names)
		if err != nil {
			return o, err
		}
		for _, name := range names {
			if qc := quickClaimOf(name, channels[name].upstreams); qc.mappingDiffers && !qc.accusable {
				mappedAway[[2]string{group, name}] = true
			}
		}
	}
	priceUnknown, mappingDiffers := false, false
	for i := range snapshot.targets {
		t := &snapshot.targets[i]
		h := histories[t.PublicName]
		if n := len(h.rows); n > 0 && h.rows[n-1].reading == model.FpQuickReadingMappingDiffers && now-h.rows[n-1].at < quickCoverageCheckedDays*budgetDaySeconds {
			mappingDiffers = true
		}
		if !t.QuickCheck {
			continue
		}
		switch h.kind {
		case quickNameAlias:
			o.QuickCoverage.Alias++
			continue
		case quickNameUnsupported, quickNameOtherVendor:
			o.QuickCoverage.Unsupported++
			continue
		}
		if mappedAway[[2]string{auditGroup(t), t.PublicName}] {
			mappingDiffers = true
			continue
		}
		o.QuickCoverage.Eligible++
		if checked[t.PublicName] > 0 {
			o.QuickCoverage.Checked7d++
			o.QuickCoverage.Checks7d += checked[t.PublicName]
		}
		if h.lastSuccess == 0 {
			o.QuickCoverage.NeverChecked++
		}
		if h.state.Reason == QuickReasonStale {
			o.QuickCoverage.Stale++
		}
		if !priceUnknown {
			price, err := deps.sitePrice(t.PublicName, auditGroup(t), snapshot.accounts[auditGroup(t)])
			if err != nil {
				return o, err
			}
			priceUnknown = price.Basis == SitePriceUnknown
		}
	}
	// The cycle is the daily plan's own (the same selection under the USD
	// cap, the group capacities and the skips, as a full day plans it, the
	// names already queued today included): none while scheduled checks
	// cannot run (a switch off, no audit account), so none is promised. A
	// round longer than results stay valid, or of which no name fits a day,
	// blames the budget only when the USD cap turned a name away; when the
	// groups' capacity alone limits it, raising the budget would not help.
	cycleTooLong, cycleCapacity := false, false
	if o.QuickCoverage.Eligible > 0 && s.Enabled && s.QuickCheckEnabled {
		est, err := EstimateQuickChecks(QuickCheckEstimateRequest{Daily: true}, now)
		if err != nil {
			return o, err
		}
		round := est.plan
		if round.rotationPicked > 0 {
			o.QuickCoverage.CycleDays = round.cycleDays
		}
		long := round.cycleDays > 0 && (round.rotationPicked == 0 || round.cycleDays > s.QuickCheckFreshDays)
		cycleTooLong = long && round.budgetLimited
		cycleCapacity = long && !round.budgetLimited && round.rotationPicked > 0
	}
	accountLow := false
	if account := snapshot.accounts[auditDefaultGroup]; account != nil && o.Targets.QuickOn > 0 {
		user, err := model.GetUserById(account.UserId, false)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return o, err
		}
		balance := 0.0
		if user != nil {
			balance = float64(user.Quota) / common.QuotaPerUnit
		}
		accountLow = balance < quickAccountLowDays*caps.Quick.USD
	}
	listedNames := o.Targets.QuickOn > 0 || deepNames > 0
	quickNames := o.Targets.QuickOn > 0
	deep := deepNames > 0

	// A missing base URL is no problem while a lab origin overrides it. The
	// warnings about deep comparison only show while a name has it on or
	// waiting.
	for _, w := range []struct {
		on   bool
		code string
	}{
		{deep && !o.Method.HasAuditSuite, OverviewWarningMethodWithoutAudit},
		{deep && !o.Log.Initialized, OverviewWarningLogNotInitialized},
		{listedNames && !o.E2E.BaseURLConfigured && !o.E2E.LabOverrideActive, OverviewWarningE2EBaseURLMissing},
		{o.Targets.WithoutActiveAccount > 0 || quickNoAccount, OverviewWarningNoAuditAccount},
		{deep && o.Baselines.Stale > 0, OverviewWarningBaselineStale},
		{deep && o.Fillers == OverviewFillersNotConfigured, OverviewWarningFillersNotConfigured},
		{deep && anchorOverdue, OverviewWarningAnchorOverdue},
		{deep && o.LineupReviewsPending > 0, OverviewWarningLineupReviewPending},
		{!reachable, OverviewWarningRootNoticeUnreachable},
		{deep && unpriced, OverviewWarningReferenceUnpriced},
		{deep && everyNDays && !hasInterval, OverviewWarningIntervalNeedsMethod},
		{s.PublicLogEnabled && relayTargets, OverviewWarningRelayPublicLog},
		{nameInvalid, OverviewWarningTargetNameInvalid},
		{restrictedInLog, OverviewWarningRestrictedNamesPublicLog},
		{quickNames && !s.Enabled, OverviewWarningQuickDailyOffMaster},
		{quickNames && s.Enabled && !s.QuickCheckEnabled, OverviewWarningQuickDailyOffQuick},
		{cycleTooLong, OverviewWarningQuickCycleTooLong},
		{cycleCapacity, OverviewWarningQuickCycleCapacity},
		{accountLow, OverviewWarningQuickAccountLow},
		{priceUnknown, OverviewWarningQuickPriceUnknown},
		{mappingDiffers, OverviewWarningQuickMappingDiffers},
		{o.Targets.Unaudited > 0, OverviewWarningNamesNotAudited},
		{deepOffInconsistent, OverviewWarningDeepOffInconsistent},
	} {
		if w.on {
			o.Warnings = append(o.Warnings, w.code)
		}
	}
	return o, nil
}

// rootNoticesReachable reports whether every enabled root user, and at
// least one, has notice settings that can deliver (dx §2.3 residual): the
// root notices of the feature go to root users only, and a notice whose
// channel lacks its address is dropped without an error. The check is
// the one NotifyUser makes before sending: an email address (and an SMTP
// server) for email, the URL for a webhook or Bark, the URL and token for
// Gotify.
func rootNoticesReachable() (bool, error) {
	var users []model.User
	if err := model.DB.Select("id", "email", "role", "status", "setting").
		Where("role = ? AND status = ?", common.RoleRootUser, common.UserStatusEnabled).
		Find(&users).Error; err != nil {
		return false, err
	}
	if len(users) == 0 {
		return false, nil
	}
	for i := range users {
		if !noticeReachable(users[i].Email, users[i].GetSetting()) {
			return false, nil
		}
	}
	return true, nil
}

// noticeReachable reports whether a notice to a user with this email and
// these settings would be sent.
func noticeReachable(email string, setting dto.UserSetting) bool {
	switch setting.NotifyType {
	case "", dto.NotifyTypeEmail:
		return common.SMTPServer != "" && (setting.NotificationEmail != "" || email != "")
	case dto.NotifyTypeWebhook:
		return setting.WebhookUrl != ""
	case dto.NotifyTypeBark:
		return setting.BarkUrl != ""
	case dto.NotifyTypeGotify:
		return setting.GotifyUrl != "" && setting.GotifyToken != ""
	}
	return false
}

// PassiveSummaryView is the admin passive summary (dp §11.2): the
// statistics of each (model, channel) pair over the current and reference
// windows of the active passive suite. Channel ids are admin data.
type PassiveSummaryView struct {
	MethodVersion   string               `json:"method_version"`
	HasPassiveSuite bool                 `json:"has_passive_suite"`
	CurrentStart    int64                `json:"current_start"`
	CurrentEnd      int64                `json:"current_end"`
	ReferenceStart  int64                `json:"reference_start"`
	ReferenceEnd    int64                `json:"reference_end"`
	Pairs           []PassivePairSummary `json:"pairs"`
}

// PassiveAdminSummary summarizes the hourly passive rows of every node at
// now with the active method's passive suite, as the detectors do,
// restricted to exactly modelKey and channelID when they are set ("" and 0
// for all). Without a passive suite there are no pairs.
func PassiveAdminSummary(ctx context.Context, now int64, modelKey string, channelID int) (PassiveSummaryView, error) {
	view := PassiveSummaryView{Pairs: []PassivePairSummary{}}
	suite, version, err := activePassiveSuite()
	view.MethodVersion = version
	if err != nil || suite == nil {
		return view, err
	}
	view.HasPassiveSuite = true
	z := newPassiveSummarizer(*suite, now)
	view.CurrentStart, view.CurrentEnd, view.ReferenceStart, view.ReferenceEnd = z.cStart, z.cEnd, z.rStart, z.rEnd
	var after int64
	for {
		if err := ctx.Err(); err != nil {
			return view, err
		}
		rows, err := model.ListFpPassiveStatsHourly(z.rStart, z.cEnd, after, passiveStatsPage)
		if err != nil {
			return view, err
		}
		for _, row := range rows {
			after = row.Id
			if (modelKey == "" || row.ModelKey == modelKey) && (channelID == 0 || row.ChannelId == channelID) {
				z.add(row)
			}
		}
		if len(rows) < passiveStatsPage {
			break
		}
	}
	view.Pairs = z.summaries()
	return view, nil
}

// ReferenceFramingView is the token framing of a reference (dp §11.2): the
// framing the passive token check uses for the audit baseline of its model
// when that baseline is this reference's (the active measured framing,
// else the L1 derivation; nil when there is none or the baseline may have
// none), and the reference's stored framings, newest first.
type ReferenceFramingView struct {
	ReferenceID int64                  `json:"reference_id"`
	ModelKey    string                 `json:"model_key"`
	BaselineID  int64                  `json:"baseline_id"`
	Allowed     bool                   `json:"allowed"`
	Effective   *TokenFraming          `json:"effective"`
	Framings    []model.FpTokenFraming `json:"framings"`
}

// ReferenceFramingStatus reads the token framing view of ref.
func ReferenceFramingStatus(ref *model.FpReference) (ReferenceFramingView, error) {
	view := ReferenceFramingView{ReferenceID: ref.Id, ModelKey: ref.ModelKey, Framings: []model.FpTokenFraming{}}
	framings, err := model.ListFpTokenFramings(ref.ModelKey)
	if err != nil {
		return view, err
	}
	for _, f := range framings {
		if f.ReferenceId == ref.Id {
			view.Framings = append(view.Framings, f)
		}
	}
	baseline, data, err := SelectAuditBaseline(ref.ModelKey)
	if err != nil || baseline == nil || baseline.ReferenceId != ref.Id {
		return view, err
	}
	view.BaselineID = baseline.Id
	view.Allowed = framingAllowed(data, baselineTokenizerModel(data))
	if !view.Allowed {
		return view, nil
	}
	suite, _, err := activePassiveSuite()
	if err != nil {
		return view, err
	}
	view.Effective, err = PassiveTokenFraming(ref.Id, data, passiveSuiteOr(suite))
	return view, err
}
