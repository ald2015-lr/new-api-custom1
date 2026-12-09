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
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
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
)

// Values of AdminOverview.Fillers.
const (
	OverviewFillersNotConfigured = "not_configured"
	OverviewFillersConfigured    = "configured"
)

// AdminOverview is the system overview of GET /api/fingerprints/admin/status
// (ds §4.1). It names no channel and no group.
type AdminOverview struct {
	Enabled              bool              `json:"enabled"`
	PublicLogEnabled     bool              `json:"public_log_enabled"`
	Method               OverviewMethod    `json:"method"`
	Log                  OverviewLog       `json:"log"`
	E2E                  OverviewE2E       `json:"e2e"`
	Targets              OverviewTargets   `json:"targets"`
	BudgetToday          []OverviewBudget  `json:"budget_today"`
	Queues               OverviewQueues    `json:"queues"`
	Baselines            OverviewBaselines `json:"baselines"`
	LineupReviewsPending int               `json:"lineup_reviews_pending"`
	// Fillers is "not_configured" until pending decision 1 gives the
	// audits a filler source.
	Fillers  string   `json:"fillers"`
	Warnings []string `json:"warnings"`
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

// OverviewE2E is where end-to-end audits go: whether the base URL (or the
// lab origin) resolves, its network policy ("" when it does not), and
// whether a lab origin overrides the base URL.
type OverviewE2E struct {
	BaseURLConfigured bool   `json:"base_url_configured"`
	Policy            string `json:"policy"`
	LabOverrideActive bool   `json:"lab_override_active"`
}

// OverviewTargets counts the enabled audit targets and those whose audit
// group has no active audit account.
type OverviewTargets struct {
	Enabled              int `json:"enabled"`
	WithoutActiveAccount int `json:"without_active_account"`
}

// OverviewBudget is today's ledger of one budget pool with its token cap
// (0 = not capped).
type OverviewBudget struct {
	Pool              string  `json:"pool"`
	CapTokens         int64   `json:"cap_tokens"`
	ReservedTokens    int64   `json:"reserved_tokens"`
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
var overviewBudgetPools = []string{model.FpBudgetPoolE2E, model.FpBudgetPoolReference, model.FpBudgetPoolRegistration}

// BuildAdminOverview reads the system overview at now (ds §4.1): the
// settings, the active method, the log, the end-to-end target, the audit
// targets and their accounts, today's budget, the run queues, the baseline
// counts and the LINEUP batches awaiting review, with a warning code for
// each condition that keeps audits from running as configured. It only
// reads.
func BuildAdminOverview(ctx context.Context, now int64) (AdminOverview, error) {
	s := operation_setting.GetFingerprintSetting()
	deps := CurrentDeps()
	o := AdminOverview{Enabled: s.Enabled, PublicLogEnabled: s.PublicLogEnabled, BudgetToday: []OverviewBudget{},
		Fillers: OverviewFillersNotConfigured, Warnings: []string{}}
	warn := func(code string) { o.Warnings = append(o.Warnings, code) }

	version, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return o, err
	}
	if version != nil {
		o.Method.ActiveVersion = version.Version
		def, err := LoadMethodDefinition(version)
		if err != nil {
			return o, err
		}
		o.Method.HasAuditSuite = def.Suite.Audit != nil
	}
	if !o.Method.HasAuditSuite {
		warn(OverviewWarningMethodWithoutAudit)
	}

	overdue, err := overviewLog(&o.Log, now)
	if err != nil {
		return o, err
	}
	if !o.Log.Initialized {
		warn(OverviewWarningLogNotInitialized)
	}

	o.E2E.LabOverrideActive = deps.E2ELabOrigin != ""
	if target, err := ResolveE2ETarget(s, deps); err == nil {
		o.E2E.BaseURLConfigured, o.E2E.Policy = true, string(target.Policy)
	} else {
		warn(OverviewWarningE2EBaseURLMissing)
	}

	targets, err := model.ListFpAuditTargets(true)
	if err != nil {
		return o, err
	}
	o.Targets.Enabled = len(targets)
	for i := range targets {
		if err := ctx.Err(); err != nil {
			return o, err
		}
		account, err := model.GetActiveFpAuditAccount(auditGroup(&targets[i]))
		if err != nil {
			return o, err
		}
		if account == nil {
			o.Targets.WithoutActiveAccount++
		}
	}
	if o.Targets.WithoutActiveAccount > 0 {
		warn(OverviewWarningNoAuditAccount)
	}

	if o.BudgetToday, err = overviewBudget(s, now); err != nil {
		return o, err
	}
	if o.Queues, err = overviewQueues(); err != nil {
		return o, err
	}

	baselines, _, err := model.ListFpBaselines("", 0, 0)
	if err != nil {
		return o, err
	}
	for _, b := range baselines {
		switch b.Status {
		case model.FpBaselineStatusActive:
			o.Baselines.Active++
		case model.FpBaselineStatusStale:
			o.Baselines.Stale++
		}
	}
	if o.Baselines.Stale > 0 {
		warn(OverviewWarningBaselineStale)
	}

	if deps.Fillers != nil {
		o.Fillers = OverviewFillersConfigured
	} else {
		warn(OverviewWarningFillersNotConfigured)
	}

	if overdue {
		warn(OverviewWarningAnchorOverdue)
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
	if o.LineupReviewsPending > 0 {
		warn(OverviewWarningLineupReviewPending)
	}

	if err := ctx.Err(); err != nil {
		return o, err
	}
	reachable, err := rootNoticesReachable()
	if err != nil {
		return o, err
	}
	if !reachable {
		warn(OverviewWarningRootNoticeUnreachable)
	}
	return o, nil
}

// overviewLog fills the log part of the overview and reports whether the
// anchors are overdue by the anchor task's rule: the newest confirmed
// Rekor anchor, or the log's creation when there is none, is more than 36
// hours old.
func overviewLog(view *OverviewLog, now int64) (overdue bool, err error) {
	state, err := model.GetFpLogState(model.DB)
	if err != nil || state == nil {
		return false, err
	}
	view.Initialized, view.TreeSize = true, state.TreeSize
	checkpoint, err := model.GetLatestFpCheckpoint()
	if err != nil {
		return false, err
	}
	if checkpoint != nil {
		view.LatestCheckpointAt = checkpoint.CreatedAt
	}
	since := state.CreatedAt
	for _, kind := range []string{model.FpAnchorKindRekor, model.FpAnchorKindOTS} {
		anchor, err := model.GetLatestConfirmedFpAnchor(kind)
		if err != nil {
			return false, err
		}
		if anchor == nil {
			continue
		}
		view.LastConfirmedAnchorAt = max(view.LastConfirmedAnchorAt, anchor.ConfirmedAt)
		if kind == model.FpAnchorKindRekor {
			since = anchor.ConfirmedAt
		}
	}
	return now-since > anchorOverdueAfter, nil
}

// overviewBudget is today's ledger of every pool, with the caps in force.
func overviewBudget(s *operation_setting.FingerprintSetting, now int64) ([]OverviewBudget, error) {
	day := BudgetDayStart(now)
	rows, err := model.ListFpBudgetDays(day, day)
	if err != nil {
		return nil, err
	}
	caps := CurrentBudgetCaps(s)
	budget := make([]OverviewBudget, 0, len(overviewBudgetPools))
	for _, pool := range overviewBudgetPools {
		b := OverviewBudget{Pool: pool}
		switch pool {
		case model.FpBudgetPoolE2E:
			b.CapTokens = caps.E2E.Tokens
		case model.FpBudgetPoolReference:
			b.CapTokens = caps.Reference.Tokens
		}
		if i := slices.IndexFunc(rows, func(d model.FpBudgetDay) bool { return d.Pool == pool }); i >= 0 {
			d := rows[i]
			b.ReservedTokens, b.SpentTokens, b.SpentUSD = d.ReservedTokens, d.SpentTokens, d.SpentUsd
			b.Requests, b.EstimatedRequests = d.Requests, d.EstimatedRequests
		}
		budget = append(budget, b)
	}
	return budget, nil
}

// overviewQueues counts the pending and running audit runs by kind.
func overviewQueues() (OverviewQueues, error) {
	counts, err := model.CountFpRunsByKindStatus(
		[]string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel, model.FpRunKindDrift},
		[]string{model.FpRunStatusPending, model.FpRunStatusRunning})
	if err != nil {
		return OverviewQueues{}, err
	}
	active := func(kind string) int64 {
		return counts[kind][model.FpRunStatusPending] + counts[kind][model.FpRunStatusRunning]
	}
	return OverviewQueues{
		E2EPending:    counts[model.FpRunKindE2E][model.FpRunStatusPending],
		E2ERunning:    counts[model.FpRunKindE2E][model.FpRunStatusRunning],
		ConfirmActive: active(model.FpRunKindConfirm),
		ChannelActive: active(model.FpRunKindChannel),
		DriftActive:   active(model.FpRunKindDrift),
	}, nil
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
