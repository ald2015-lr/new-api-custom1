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
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	mrand "math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// What is audited and how runs start (dr §5, §6.1-§6.3): the audited
// models and their baselines, the daily plan of scheduled audits, and the
// start transaction of a run, which claims it, passes its gates, draws its
// batches, fixes its seed and plan, and admits it to the budget.

const (
	// auditedModelsTTL is how long AuditedModels serves a cached answer.
	auditedModelsTTL int64 = 60
	// auditDefaultGroup is the audit group of a target without one.
	auditDefaultGroup = "default"
	// Daily plan (dr §6.1): the next day is planned from 23:00 UTC; a run
	// starts at least 5 minutes after it is planned; two runs of a model
	// are at least a window plus 30 minutes apart, drawn by rejection.
	planDayLeadSeconds    int64 = 3600
	planStartDelay        int64 = 300
	planSeparationExtra   int64 = 1800
	planSeparationTries         = 100
	planDeferMinSeconds   int64 = 10 * 60
	planDeferMaxSeconds   int64 = 60 * 60
	auditBatchMinPerLayer       = 2
	auditBatchMaxDraws          = 3
)

// ErrAuditIncompatible is wrapped by AuditCompatible's refusals.
var ErrAuditIncompatible = errors.New("fingerprint: the baseline was not measured under the audit method's probe rules")

// AuditedModel is one model the end-to-end audits cover, with the baseline
// they use and why it is not audited now (Skip). DP's passive index maps a
// public name to it.
type AuditedModel struct {
	TargetID   int64
	PublicName string
	ModelKey   string
	// BaselineKey is the model key whose baseline audits the target
	// (FpAuditTarget.BaselineKey).
	BaselineKey   string
	AuditGroup    string
	ReferenceID   int64
	SourceType    string
	BaselineID    int64
	BaselineStale bool
	// Skip is "" or a reason: no_baseline, method_incompatible,
	// name_invalid_for_protocol, bank_low or account_missing.
	Skip string
}

// auditedModelsCache is the last AuditedModels answer.
var auditedModelsCache struct {
	sync.Mutex
	at     int64
	models []AuditedModel
}

// AuditedModels returns the enabled audit targets, each with the baseline
// SelectAuditBaseline picks and its skip reason, cached for 60 seconds.
func AuditedModels(now int64) ([]AuditedModel, error) {
	auditedModelsCache.Lock()
	defer auditedModelsCache.Unlock()
	if auditedModelsCache.models != nil && now >= auditedModelsCache.at && now-auditedModelsCache.at < auditedModelsTTL {
		return slices.Clone(auditedModelsCache.models), nil
	}
	models, err := auditedModels(now)
	if err != nil {
		return nil, err
	}
	auditedModelsCache.at, auditedModelsCache.models = now, models
	return slices.Clone(models), nil
}

// resetAuditedModelsCache drops the cached AuditedModels answer.
func resetAuditedModelsCache() {
	auditedModelsCache.Lock()
	auditedModelsCache.models = nil
	auditedModelsCache.Unlock()
}

func auditedModels(now int64) ([]AuditedModel, error) {
	targets, err := model.ListFpAuditTargets(true)
	if err != nil {
		return nil, err
	}
	def, defErr := activeAuditMethod(model.DB)
	models := make([]AuditedModel, 0, len(targets))
	for _, target := range targets {
		m := AuditedModel{TargetID: target.Id, PublicName: target.PublicName, ModelKey: target.ModelKey,
			BaselineKey: target.BaselineKey(), AuditGroup: auditGroup(&target)}
		baseline, data, err := selectAuditBaseline(model.DB, m.BaselineKey)
		if err != nil {
			return nil, err
		}
		if baseline == nil {
			m.Skip = AuditGateNoBaseline
			models = append(models, m)
			continue
		}
		m.ReferenceID, m.SourceType, m.BaselineID = baseline.ReferenceId, baseline.SourceType, baseline.Id
		switch {
		case defErr != nil:
			m.Skip = AuditGateMethodIncompatible
		case auditCompatible(model.DB, def, data) != nil:
			m.Skip = AuditGateMethodIncompatible
		}
		m.BaselineStale = baseline.Status == model.FpBaselineStatusStale || defErr == nil && !baselineFresh(baseline, now, def.Thresholds)
		if m.Skip == "" && nameInvalidForProtocol(&target, data) {
			m.Skip = AuditGateNameInvalidForProtocol
		}
		if m.Skip == "" {
			for _, layer := range []string{LayerKBF, LayerFC} {
				candidates, err := auditBatchCandidates(model.DB, m.BaselineKey, layer, data)
				if err != nil {
					return nil, err
				}
				if eligibleBatches(candidates, def.Suite.Bank, nil, now) < auditBatchMinPerLayer {
					m.Skip = AuditGateBankLow
					break
				}
			}
		}
		if m.Skip == "" {
			account, err := model.GetActiveFpAuditAccount(m.AuditGroup)
			if err != nil {
				return nil, err
			}
			if account == nil {
				m.Skip = AuditGateAccountMissing
			}
		}
		models = append(models, m)
	}
	return models, nil
}

// auditGroup is the user group the target is audited in.
func auditGroup(target *model.FpAuditTarget) string {
	if target.AuditGroup == "" {
		return auditDefaultGroup
	}
	return target.AuditGroup
}

// runBaselineKey is the baseline key a run is started with, read with db:
// a drift run's own model key; else BaselineKey of the target named by
// audit_target_id; the run's model key when it names none or the target
// is gone. It must pick the key begin() picks (it loads the target by id
// only), or the start would race forever (errStartRaced).
func runBaselineKey(db *gorm.DB, run *model.FpRun) (string, error) {
	if run.Kind == model.FpRunKindDrift || run.AuditTargetId <= 0 {
		return run.ModelKey, nil
	}
	target, err := model.GetFpAuditTargetTx(db, run.AuditTargetId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return run.ModelKey, nil
	}
	if err != nil {
		return "", err
	}
	return target.BaselineKey(), nil
}

// baselineKeyOf is target.BaselineKey(), or fallback for a nil target.
func baselineKeyOf(target *model.FpAuditTarget, fallback string) string {
	if target == nil {
		return fallback
	}
	return target.BaselineKey()
}

// targetsSharingBaseline are the audit targets whose BaselineKey is key,
// read with db (ListFpAuditTargetsTx filtered in Go: exact on MySQL too).
func targetsSharingBaseline(db *gorm.DB, key string, enabledOnly bool) ([]model.FpAuditTarget, error) {
	targets, err := model.ListFpAuditTargetsTx(db, enabledOnly)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(targets, func(t model.FpAuditTarget) bool { return t.BaselineKey() != key }), nil
}

// baselineAuditRate is the scheduled audits a day that draw on the bank of
// baseline key: auditRate summed over the enabled targets sharing it.
func baselineAuditRate(db *gorm.DB, def MethodDefinition, s *operation_setting.FingerprintSetting, key string) (float64, error) {
	targets, err := targetsSharingBaseline(db, key, true)
	if err != nil {
		return 0, err
	}
	rate := 0.0
	for i := range targets {
		rate += auditRate(def, s, &targets[i])
	}
	return rate, nil
}

// nameInvalidForProtocol reports the gate name_invalid_for_protocol of
// target over the baseline data: the target is audited on the Gemini path
// (the baseline's protocol, or the protocol AuditProtocol gives with the
// target's override, is gemini) and its public name cannot be sent there.
func nameInvalidForProtocol(target *model.FpAuditTarget, data BaselineData) bool {
	gemini := data.Protocol == ProtocolGemini || AuditProtocol(data, Protocol(target.AuditProtocol)) == ProtocolGemini
	return gemini && !GeminiModelNameValid(target.PublicName)
}

// activeAuditMethod is the active method read with db; an error when none is
// active or it has no audit suite (dr §3: no audit is planned under such a
// version).
func activeAuditMethod(db *gorm.DB) (MethodDefinition, error) {
	version, err := model.GetActiveFpMethodVersionTx(db)
	if err != nil {
		return MethodDefinition{}, err
	}
	if version == nil {
		return MethodDefinition{}, fmt.Errorf("%w: no method version is active", ErrAuditIncompatible)
	}
	def, err := LoadMethodDefinition(version)
	if err != nil {
		return MethodDefinition{}, err
	}
	if def.Suite.Audit == nil {
		return MethodDefinition{}, fmt.Errorf("%w: method version %s has no audit suite", ErrAuditIncompatible, def.Version)
	}
	return def, nil
}

// SelectAuditBaseline is the baseline the audits of a model use (dr §5.2):
// among its active and stale baselines the newest official one whenever
// there is one, fresh or stale (binding: official wins), else the newest
// OpenRouter one; nil when there is neither.
func SelectAuditBaseline(modelKey string) (*model.FpBaseline, BaselineData, error) {
	return selectAuditBaseline(model.DB, modelKey)
}

func selectAuditBaseline(db *gorm.DB, modelKey string) (*model.FpBaseline, BaselineData, error) {
	candidates, err := model.ListFpBaselinesByStatusTx(db, modelKey,
		[]string{model.FpBaselineStatusActive, model.FpBaselineStatusStale})
	if err != nil {
		return nil, BaselineData{}, err
	}
	picked := auditBaseline(candidates)
	if picked == nil {
		return nil, BaselineData{}, nil
	}
	var data BaselineData
	if err := common.UnmarshalJsonStr(string(picked.Data), &data); err != nil {
		return nil, BaselineData{}, &storedDataError{fmt.Errorf("fingerprint: decode baseline %d: %w", picked.Id, err)}
	}
	return picked, data, nil
}

// baselineFresh reports whether an audit may rely on the baseline at now:
// it is active and its last passed drift check, or its capture when it was
// never checked, is at most BaselineMaxAgeDays old (dr §5.3).
func baselineFresh(b *model.FpBaseline, now int64, th judge.Thresholds) bool {
	return b.Status == model.FpBaselineStatusActive && judge.IsBaselineFresh(max(b.VerifiedAt, b.CapturedAt), now, th)
}

// AuditCompatible reports whether audits under def may use baseline b (dr
// §5.3), or why not (an error wrapping ErrAuditIncompatible): def has an
// audit suite; b was measured under a method with the same template
// version, KBF answer rules and FC normalization; b asked as many KBF items
// per request as def does; b counted empty FC answers by def's rule; and b
// has its L1, KBF and FC fingerprints. The audit's own method decides
// thresholds and tests.
func AuditCompatible(def MethodDefinition, b BaselineData) error {
	return auditCompatible(model.DB, def, b)
}

func auditCompatible(db *gorm.DB, def MethodDefinition, b BaselineData) error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrAuditIncompatible}, args...)...)
	}
	if def.Suite.Audit == nil {
		return refuse("method version %s has no audit suite", def.Version)
	}
	if b.L1 == nil || b.KBF == nil || b.FC == nil {
		return refuse("the baseline lacks its L1, KBF or FC fingerprint")
	}
	if b.KBF.ItemsPerRequest != def.Suite.KBF.ItemsPerRequest {
		return refuse("the baseline asked %d KBF items per request, the method %d", b.KBF.ItemsPerRequest, def.Suite.KBF.ItemsPerRequest)
	}
	if b.FC.EmptyRule != def.Suite.Audit.FC.EmptyAnswer {
		return refuse("the baseline counted empty FC answers by rule %q, the method by %q", b.FC.EmptyRule, def.Suite.Audit.FC.EmptyAnswer)
	}
	baselineDef := def
	if b.MethodVersion != def.Version {
		versions, err := model.ListFpMethodVersionsTx(db, false)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(versions, func(v model.FpMethodVersion) bool { return v.Version == b.MethodVersion })
		if i < 0 {
			return refuse("the baseline's method version %s does not exist", b.MethodVersion)
		}
		if baselineDef, err = LoadMethodDefinition(&versions[i]); err != nil {
			return err
		}
	}
	if baselineDef.Suite.TemplateVersion != def.Suite.TemplateVersion {
		return refuse("template version %s differs from %s", baselineDef.Suite.TemplateVersion, def.Suite.TemplateVersion)
	}
	if !slices.EqualFunc(kbfAnswerRules(baselineDef), kbfAnswerRules(def), func(a, b probe.KBFDomain) bool { return a == b }) {
		return refuse("the KBF answer rules differ")
	}
	bf, df := baselineDef.Suite.FC, def.Suite.FC
	if bf.Normalization != df.Normalization || bf.MaxAnswerRunes != df.MaxAnswerRunes || bf.OtherCategory != df.OtherCategory {
		return refuse("the FC normalization differs")
	}
	return nil
}

// kbfAnswerRules are the answer rules of a method's KBF domains, by id.
func kbfAnswerRules(def MethodDefinition) []probe.KBFDomain {
	rules := make([]probe.KBFDomain, 0, len(def.Suite.KBF.Domains))
	for _, d := range def.Suite.KBF.Domains {
		rules = append(rules, probe.KBFDomain{ID: d.ID, Unit: d.Unit, Rule: d.Rule, Min: d.Min, Max: d.Max, Integer: d.Integer})
	}
	slices.SortFunc(rules, func(a, b probe.KBFDomain) int { return strings.Compare(a.ID, b.ID) })
	return rules
}

// auditBatchCandidates are the batches of the model an audit may draw for
// layer, read with db (dr §6.3): for KBF and FC the batches the baseline
// lists, so a derived baseline can reuse its parent's; for LINEUP the
// model's reviewed LINEUP batches. Inactive batches are left out.
func auditBatchCandidates(db *gorm.DB, modelKey, layer string, data BaselineData) ([]model.FpProbeBatch, error) {
	var ids []string
	switch layer {
	case LayerKBF:
		if data.KBF != nil {
			ids = data.KBF.BatchIDs
		}
	case LayerFC:
		if data.FC != nil {
			ids = data.FC.BatchIDs
		}
	case LayerLineup:
		var err error
		ids, err = model.ListFpProbeBatchIDsTx(db, model.FpProbeBatchFilter{Layer: LayerLineup, ModelKey: modelKey, Status: model.FpBatchStatusActive})
		if err != nil {
			return nil, err
		}
	}
	rows, err := model.GetFpProbeBatchesTx(db, ids)
	if err != nil {
		return nil, err
	}
	candidates := make([]model.FpProbeBatch, 0, len(rows))
	for _, id := range ids {
		b, ok := rows[id]
		if !ok || b.Status != model.FpBatchStatusActive || b.Layer != layer || b.ModelKey != modelKey ||
			layer == LayerLineup && b.ReviewedAt <= 0 || slices.ContainsFunc(candidates, func(c model.FpProbeBatch) bool { return c.BatchId == id }) {
			continue
		}
		candidates = append(candidates, b)
	}
	return candidates, nil
}

// eligibleBatches counts the candidates an audit may draw at now, besides
// the excluded ones, under the method's bank limits.
func eligibleBatches(candidates []model.FpProbeBatch, bank BankSuite, exclude map[string]bool, now int64) int {
	n := 0
	for _, b := range candidates {
		if BatchEligible(b, bank.MaxUses, bank.MaxDays, now) && !exclude[b.BatchId] {
			n++
		}
	}
	return n
}

// cryptoSource is a math/rand/v2 source reading crypto/rand: the secret
// randomness of schedules, plans and batch draws (dr §6.4).
type cryptoSource struct{}

func (cryptoSource) Uint64() uint64 {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error (it crashes instead).
	return binary.BigEndian.Uint64(b[:])
}

// newSecretRand returns the secret random source of schedules, plans and
// batch draws. Tests may replace it.
var newSecretRand = func() *mrand.Rand { return mrand.New(cryptoSource{}) }

// ---------------------------------------------------------------------------
// Daily plan (dr §6.1)
// ---------------------------------------------------------------------------

// PlanDaySummary is what PlanAuditDay did for one day.
type PlanDaySummary struct {
	Day int64 `json:"day"`
	// Planned runs were inserted; AlreadyPlanned targets had runs for the
	// day before (or, audited every N days, their window had its audit).
	Planned        int `json:"planned"`
	AlreadyPlanned int `json:"already_planned"`
	// Of the targets audited every N days: NotDue are before the keyed day
	// of their window, CaughtUp were planned on a later day of the window
	// because the keyed day had no audit, and Missed had a previous window
	// end without one (audit_window_missed).
	NotDue   int `json:"not_due"`
	CaughtUp int `json:"caught_up"`
	Missed   int `json:"missed"`
	// Lowered: the budget lowered the frequency; Removed audits were taken
	// off the day, and Dropped models got none.
	Lowered bool     `json:"lowered"`
	Removed int      `json:"removed"`
	Dropped []string `json:"dropped,omitempty"`
	// Lab: a lab instance plans no scheduled audit.
	Lab bool `json:"lab"`
	// Reason is why nothing was planned: method_incompatible when no method
	// version with an audit suite is active (dr §3).
	Reason string `json:"reason,omitempty"`
}

// PlanAuditDays plans the scheduled audits of today and, from 23:00 UTC,
// of tomorrow (the e2e tick's first step).
func PlanAuditDays(now int64) ([]PlanDaySummary, error) {
	today := BudgetDayStart(now)
	var summaries []PlanDaySummary
	for _, day := range []int64{today, today + budgetDaySeconds} {
		if now < day-planDayLeadSeconds {
			continue
		}
		summary, err := PlanAuditDay(day, now)
		if err != nil {
			return summaries, err
		}
		summaries = append(summaries, summary)
	}
	return summaries, nil
}

// planTarget is one target in the daily plan; window is set for a target
// audited every N days.
type planTarget struct {
	target   model.FpAuditTarget
	n        int
	expected Amount
	lastRun  int64
	window   *AuditWindow
}

// PlanAuditDay plans the scheduled e2e audits of the UTC day starting at
// dayStart, from now on (dr §6.1). Each enabled target audited daily (N =
// 1) with no scheduled run that day gets its audits_per_day (or the
// setting) runs. A target audited every N ≥ 2 days (auditIntervalDays)
// gets one run in its window (AuditWindow), planned on the window's keyed
// day or, when that day ended without an audit, on the next day of the
// window that fits: none when the window has a scheduled run that spent or
// may spend, none on a day that already holds a scheduled run of any
// status (a refused start is not planned again that day), and none before
// the keyed day; a window that ends without an audit is not made up, and
// on the first day of the next one root gets audit_window_missed when the
// budget, a confirm or downtime lost it (auditWindowMissed). The counts
// are lowered when their expected cost, together with that of the day's
// scheduled runs planned earlier, exceeds the e2e cap less the confirm
// reserve: the largest counts first, then, at one audit each, the models
// audited least recently are kept. Counting the earlier runs keeps a
// lowering in force for the rest of the day: a model it dropped is not
// planned again at the next tick. Start times come from crypto/rand,
// uniform on [max(day, now+5 min), day end − window] and a window plus 30
// minutes apart, and are persisted: a seeded stream would make the
// schedule predictable. Nothing is planned on a lab instance, nor without
// an active method that has an audit suite.
func PlanAuditDay(dayStart, now int64) (PlanDaySummary, error) {
	summary := PlanDaySummary{Day: dayStart}
	if BudgetDayStart(dayStart) != dayStart {
		return summary, fmt.Errorf("fingerprint: %d is not the start of a UTC day", dayStart)
	}
	deps := CurrentDeps()
	if deps.E2ELabOrigin != "" {
		summary.Lab = true
		return summary, nil
	}
	s := operation_setting.GetFingerprintSetting()
	if !s.Enabled || now < dayStart-planDayLeadSeconds || now >= dayStart+budgetDaySeconds {
		return summary, nil
	}
	window := int64(s.AuditWindowMinutes) * 60
	lo, hi := max(dayStart, now+planStartDelay), dayStart+budgetDaySeconds-window
	if lo > hi {
		return summary, nil
	}
	def, err := activeAuditMethod(model.DB)
	if errors.Is(err, ErrAuditIncompatible) {
		summary.Reason = AuditGateMethodIncompatible
		return summary, nil
	}
	if err != nil {
		return summary, err
	}
	targets, err := model.ListFpAuditTargets(true)
	if err != nil {
		return summary, err
	}
	dayEnd := dayStart + budgetDaySeconds
	var plan []*planTarget
	var earlier Amount
	var windowKey []byte
	for _, target := range targets {
		expected, _, err := auditExpectedCost(def, target.BaselineKey())
		if err != nil {
			return summary, err
		}
		if n := auditIntervalDays(def, s, &target); n >= 2 {
			if windowKey == nil {
				if windowKey, err = DataSubkey(auditIntervalKeyLabel); err != nil {
					return summary, err
				}
			}
			w := auditWindowOf(windowKey, target.Id, n, dayStart, windowLabelAudit)
			pt, spendingToday, err := planWindowTarget(&summary, target, w, dayStart, now)
			if err != nil {
				return summary, err
			}
			earlier = earlier.Add(scaleAmount(expected, float64(spendingToday)))
			if pt != nil {
				pt.expected = expected
				plan = append(plan, pt)
			}
			continue
		}
		count, err := model.CountFpScheduledRunsTx(model.DB, target.Id, dayStart, dayEnd)
		if err != nil {
			return summary, err
		}
		if count > 0 {
			summary.AlreadyPlanned++
			spending, err := model.CountFpSpendingScheduledRunsTx(model.DB, target.Id, dayStart, dayEnd)
			if err != nil {
				return summary, err
			}
			earlier = earlier.Add(scaleAmount(expected, float64(spending)))
			continue
		}
		pt := &planTarget{target: target, n: target.AuditsPerDay, expected: expected}
		if pt.n <= 0 {
			pt.n = s.AuditsPerModelPerDay
		}
		status, err := model.GetFpModelStatus(target.ModelKey, model.FpPathE2E)
		if err != nil {
			return summary, err
		}
		if status != nil {
			pt.lastRun = status.LastRunAt
		}
		plan = append(plan, pt)
	}
	before := 0
	for _, pt := range plan {
		before += pt.n
	}
	caps := CurrentBudgetCaps(s)
	lowerAuditFrequency(plan, earlier, caps.E2E, 1-min(max(s.ConfirmReserveShare, 0), 1))
	for _, pt := range plan {
		summary.Removed += pt.n
		if pt.n == 0 {
			summary.Dropped = append(summary.Dropped, pt.target.ModelKey)
		}
		if pt.n > 0 && pt.window != nil && pt.window.Day > pt.window.Keyed {
			summary.CaughtUp++
		}
	}
	summary.Removed = before - summary.Removed
	summary.Lowered = summary.Removed > 0
	slices.Sort(summary.Dropped)

	r := newSecretRand()
	for _, pt := range plan {
		inserted, err := insertScheduledRuns(pt.target, drawAuditStarts(pt.n, lo, hi, window+planSeparationExtra, r), dayStart, pt.window)
		if err != nil {
			return summary, err
		}
		summary.Planned += inserted
	}
	if summary.Lowered {
		day := BudgetDayName(dayStart)
		if _, err := NotifyRoot(NoticeBudgetFrequencyLowered, "budget:"+model.FpBudgetPoolE2E+":"+day,
			map[string]any{"Pool": model.FpBudgetPoolE2E, "Day": day, "Skipped": summary.Removed}); err != nil {
			common.SysError(common.LogText("fingerprint budget notice of day %s could not be sent: %v", day, err))
		}
	}
	return summary, nil
}

// planWindowTarget is the daily plan of a target audited every N days on
// the day starting at dayStart of its window w (see PlanAuditDay): the
// candidate of one audit, or nil when the window has its audit, the day
// holds a scheduled run, or the keyed day is still ahead, counted in
// summary; and how many of the day's scheduled runs spent or may spend,
// whose cost the plan counts before it. On the first day of a window that
// has begun it first sends audit_window_missed about the previous window.
func planWindowTarget(summary *PlanDaySummary, target model.FpAuditTarget, w AuditWindow, dayStart, now int64) (*planTarget, int64, error) {
	dayEnd := dayStart + budgetDaySeconds
	if w.Day == 0 && now >= dayStart {
		missed, err := auditWindowMissed(target, w)
		if err != nil {
			return nil, 0, err
		}
		if missed {
			summary.Missed++
			start := BudgetDayName(w.Start - int64(w.Days)*budgetDaySeconds)
			if _, err := NotifyRoot(NoticeAuditWindowMissed, "window:"+target.ModelKey+":"+start,
				map[string]any{"Model": target.ModelKey, "Start": start, "Days": w.Days}); err != nil {
				common.SysError(common.LogText("fingerprint audit_window_missed notice of model %s could not be sent: %v", target.ModelKey, err))
			}
		}
	}
	spending, err := model.CountFpSpendingScheduledRunsTx(model.DB, target.Id, w.Start, w.End())
	if err != nil {
		return nil, 0, err
	}
	if spending > 0 {
		summary.AlreadyPlanned++
		today, err := model.CountFpSpendingScheduledRunsTx(model.DB, target.Id, dayStart, dayEnd)
		return nil, today, err
	}
	count, err := model.CountFpScheduledRunsTx(model.DB, target.Id, dayStart, dayEnd)
	if err != nil {
		return nil, 0, err
	}
	switch {
	case count > 0:
		summary.AlreadyPlanned++
		return nil, 0, nil
	case w.Day < w.Keyed:
		summary.NotDue++
		return nil, 0, nil
	}
	pt := &planTarget{target: target, n: 1, window: &w}
	status, err := model.GetFpModelStatus(target.ModelKey, model.FpPathE2E)
	if err != nil {
		return nil, 0, err
	}
	if status != nil {
		pt.lastRun = status.LastRunAt
	}
	return pt, 0, nil
}

// lowerAuditFrequency lowers the planned counts until their expected cost,
// added to the fixed cost of the runs planned before, fits scale × cap (dr
// §6.1): while it does not and a count is above 1, the largest count drops
// by one (ties: the lowest target id); then, at one audit each, the models
// audited least recently are kept (ties by id) as long as the sum fits, and
// the others get none.
func lowerAuditFrequency(plan []*planTarget, fixed, cap Amount, scale float64) {
	total := func() Amount {
		var sum Amount
		for _, pt := range plan {
			for range pt.n {
				sum = sum.Add(pt.expected)
			}
		}
		return sum
	}
	for !fits(fixed, Amount{}, total(), cap, scale) {
		var largest *planTarget
		for _, pt := range plan {
			if pt.n > 1 && (largest == nil || pt.n > largest.n) {
				largest = pt
			}
		}
		if largest == nil {
			break
		}
		largest.n--
	}
	if fits(fixed, Amount{}, total(), cap, scale) {
		return
	}
	order := slices.Clone(plan)
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].lastRun != order[j].lastRun {
			return order[i].lastRun < order[j].lastRun
		}
		return order[i].target.Id < order[j].target.Id
	})
	var kept Amount
	for _, pt := range order {
		if pt.n == 0 {
			continue
		}
		if fits(fixed, kept, pt.expected, cap, scale) {
			kept = kept.Add(pt.expected)
			continue
		}
		pt.n = 0
	}
}

// drawAuditStarts draws n start times uniformly on [lo, hi], every two at
// least sep apart, by rejection; after planSeparationTries failures the
// starts are evenly spaced with jitter.
func drawAuditStarts(n int, lo, hi, sep int64, r stats.Rand) []int64 {
	if n <= 0 || lo > hi {
		return nil
	}
	span := hi - lo + 1
	draw := func() int64 { return lo + int64(r.Float64()*float64(span)) }
	for range planSeparationTries {
		starts := make([]int64, n)
		for i := range starts {
			starts[i] = draw()
		}
		slices.Sort(starts)
		ok := true
		for i := 1; i < n; i++ {
			if starts[i]-starts[i-1] < sep {
				ok = false
				break
			}
		}
		if ok {
			return starts
		}
	}
	step := span / int64(n)
	starts := make([]int64, n)
	for i := range starts {
		jitter := int64(0)
		if slack := step - sep; slack > 0 {
			jitter = int64(r.Float64() * float64(slack))
		}
		starts[i] = min(lo+int64(i)*step+jitter, hi)
	}
	return starts
}

// insertScheduledRuns inserts the scheduled runs of a target for the day
// in one transaction under the model's status row lock, unless the day was
// planned meanwhile or, for a target audited every N days (window set),
// its window got a run that spent or may spend: two planners, such as
// today's and tomorrow's at 23:00, never give one window two audits. It
// returns how many it inserted.
func insertScheduledRuns(target model.FpAuditTarget, starts []int64, dayStart int64, window *AuditWindow) (int, error) {
	inserted := 0
	err := model.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := model.LockFpModelStatus(tx, target.ModelKey, model.FpPathE2E); err != nil {
			return err
		}
		count, err := model.CountFpScheduledRunsTx(tx, target.Id, dayStart, dayStart+budgetDaySeconds)
		if err != nil || count > 0 {
			return err
		}
		if window != nil {
			if count, err = model.CountFpSpendingScheduledRunsTx(tx, target.Id, window.Start, window.End()); err != nil || count > 0 {
				return err
			}
		}
		for _, start := range starts {
			run := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: target.ModelKey, AuditTargetId: target.Id,
				Status: model.FpRunStatusPending, ScheduledAt: start, TriggerKind: model.FpTriggerScheduled, LogIndex: model.FpLogIndexNone}
			if err := model.CreateFpRunTx(tx, run); err != nil {
				return err
			}
		}
		inserted = len(starts)
		return nil
	})
	if err != nil {
		inserted = 0
	}
	return inserted, err
}

// auditExpectedCost is the expected cost of one audit of the model (dr
// §16.2) on the audited side and on the reference side, from its
// baseline's measured token means and a nominal plan; zero without a
// baseline.
func auditExpectedCost(def MethodDefinition, modelKey string) (expected, refExpected Amount, err error) {
	baseline, data, err := SelectAuditBaseline(modelKey)
	if err != nil || baseline == nil {
		return Amount{}, Amount{}, err
	}
	prof, err := BaselineTokens(baseline.Id)
	if err != nil {
		return Amount{}, Amount{}, err
	}
	price, _, err := baselineReference(baseline)
	if err != nil {
		return Amount{}, Amount{}, err
	}
	expected, _, refExpected, _ = EstimateRun(nominalAuditSlots(def, data), prof, data.Profile.Limits, def.Suite.Lineup.References, price)
	return expected, refExpected, nil
}

// TargetBudget is the expected cost of the scheduled audits of one enabled
// audit target (GET …/budget): per audit on the audited side and on the
// reference side (auditExpectedCost; zero without a baseline), the
// scheduled audits it gets a day (auditRate: its audits_per_day, or 1/N
// when it is audited every N days), and their expected cost a day.
type TargetBudget struct {
	TargetID     int64   `json:"target_id"`
	Model        string  `json:"model"`
	PerAudit     Amount  `json:"per_audit"`
	RefPerAudit  Amount  `json:"ref_per_audit"`
	AuditsPerDay float64 `json:"audits_per_day"`
	PerDay       Amount  `json:"per_day"`
	RefPerDay    Amount  `json:"ref_per_day"`
}

// TargetBudgets are the TargetBudget of every enabled audit target under
// the active method, in target order; none without an active method that
// has an audit suite.
func TargetBudgets() ([]TargetBudget, error) {
	budgets := []TargetBudget{}
	def, err := activeAuditMethod(model.DB)
	if errors.Is(err, ErrAuditIncompatible) {
		return budgets, nil
	}
	if err != nil {
		return nil, err
	}
	s := operation_setting.GetFingerprintSetting()
	targets, err := model.ListFpAuditTargets(true)
	if err != nil {
		return nil, err
	}
	for _, target := range targets {
		b := TargetBudget{TargetID: target.Id, Model: target.ModelKey, AuditsPerDay: auditRate(def, s, &target)}
		if b.PerAudit, b.RefPerAudit, err = auditExpectedCost(def, target.BaselineKey()); err != nil {
			return nil, err
		}
		b.PerDay, b.RefPerDay = scaleAmount(b.PerAudit, b.AuditsPerDay), scaleAmount(b.RefPerAudit, b.AuditsPerDay)
		budgets = append(budgets, b)
	}
	return budgets, nil
}

// baselineReference is the list price of the baseline's reference and
// whether the reference can answer: it exists and is enabled. A missing
// reference is priced at zero.
func baselineReference(b *model.FpBaseline) (Price, bool, error) {
	ref, err := model.GetFpReference(b.ReferenceId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Price{Basis: PriceBasisReferenceList}, false, nil
	}
	if err != nil {
		return Price{}, false, err
	}
	return Price{InPerM: ref.PriceInputPerM, OutPerM: ref.PriceOutputPerM, Basis: PriceBasisReferenceList}, ref.Enabled, nil
}

// nominalAuditSlots are the planned rows of a typical audit under def for
// a cost estimate: full L1 rounds, a full KBF batch asked in every round, a
// full FC batch, the LINEUP turns with their spares in strict mode, the L0
// check where it applies, and, when fillers would be sent now
// (fillersUsable), round(filler_ratio × probe requests) filler slots at the
// probes' count-weighted mean output limit. They carry layers only (a
// filler slot its limit in Round).
func nominalAuditSlots(def MethodDefinition, data BaselineData) []model.FpRunRequest {
	suite := def.Suite
	var slots []model.FpRunRequest
	add := func(layer string, n int, conditional bool) {
		for range max(n, 0) {
			slots = append(slots, model.FpRunRequest{Layer: layer, Conditional: conditional})
		}
	}
	counts := nominalProbeCounts(def, data)
	add(LayerL1, counts.L1, false)
	add(LayerKBF, counts.KBF, false)
	add(LayerFC, counts.FC, false)
	if suite.Lineup.Enabled {
		add(LayerLineup, counts.Lineup, false)
		add(LayerLineup, suite.Audit.Lineup.SpareTurns, true)
	}
	add(LayerL0, counts.L0, false)
	s := operation_setting.GetFingerprintSetting()
	if usable, _, err := fillersUsable(def, s); err == nil && usable {
		limit := fillerMeanLimit(counts, data.Profile.Limits, suite.Audit.FillerRule.MaxOutputTokens)
		for range FillerCount(s.FillerRatio, counts.total()) {
			slots = append(slots, model.FpRunRequest{Layer: LayerFiller, SlotRole: model.FpSlotRoleFiller, Round: limit})
		}
	}
	return slots
}

// nominalProbeCounts are the probe requests per layer of a typical audit
// under def (nominalAuditSlots without the spares and fillers).
func nominalProbeCounts(def MethodDefinition, data BaselineData) FillerLayerCounts {
	suite := def.Suite
	counts := FillerLayerCounts{
		L1:  suite.L1.AuditRounds * suite.Audit.L1.StringsPerRound,
		KBF: suite.KBF.BatchSize * suite.KBF.AuditRounds,
		FC:  suite.FC.QuestionsPerBatch * suite.FC.AuditSamples,
	}
	if suite.Lineup.Enabled {
		counts.Lineup = suite.Lineup.Turns
	}
	if L0Applies(suite.Audit.L0, data) {
		counts.L0 = 1
	}
	return counts
}

// ---------------------------------------------------------------------------
// Run start (dr §6.2-§6.5)
// ---------------------------------------------------------------------------

// StartOutcome is what StartAuditRun did with a pending run.
type StartOutcome struct {
	// Started: the run is running with its plan written.
	Started bool
	// Deferred: an e2e run was moved behind a confirm of its model, or a
	// confirm waits for, or was rescheduled by, its review re-check.
	Deferred bool
	// Cancelled: the run was refused with Reason.
	Cancelled bool
	Reason    string
	// Lost: the run was no longer pending (another node started it, or root
	// cancelled it).
	Lost bool
	// Skipped are the layers the plan left out, with their reasons.
	Skipped   map[string]string
	Admission Admission
}

// AuditRunOptions are the options of a lab evaluation run (dr §26.2). They
// are stored under "eval" in the pending run's progress JSON (StartEvalRuns
// writes them) and read when the run starts. A manual e2e audit may carry
// its own send window as "window_seconds" in the pending run's progress
// JSON (EnqueueManualAudit writes it, dr §18). Every other run starts with
// the defaults: its target's group, the audit window, batch uses counted.
type AuditRunOptions struct {
	// Scenario is the evaluation tag; the run's trigger_ref is
	// "eval:<scenario>".
	Scenario string `json:"scenario"`
	// AuditGroup is the scenario's user group, whose audit account sends the
	// run (dr §26.1); "" means the target's group.
	AuditGroup string `json:"audit_group,omitempty"`
	// WindowSeconds is the send window; 0 means audit_window_minutes.
	WindowSeconds int64 `json:"window_seconds,omitempty"`
	// CountBatchUse false leaves the batch uses unchanged (deviation R20):
	// the run still needs active batches, re-read under lock. A member a
	// run stored before (fillers) is ignored.
	CountBatchUse bool `json:"count_batch_use"`
}

// auditRunOptions are the start options of run: an evaluation run's from
// its progress JSON; a manual e2e audit's the defaults with the window its
// progress JSON names; the defaults for every other run.
func auditRunOptions(run *model.FpRun) (AuditRunOptions, error) {
	eval := run.TriggerKind == model.FpTriggerEval
	manual := run.TriggerKind == model.FpTriggerManual && run.Kind == model.FpRunKindE2E
	if !eval && !manual {
		return AuditRunOptions{CountBatchUse: true}, nil
	}
	var progress struct {
		Eval          AuditRunOptions `json:"eval"`
		WindowSeconds int64           `json:"window_seconds"`
	}
	if run.Progress != "" {
		if err := common.UnmarshalJsonStr(run.Progress, &progress); err != nil {
			return AuditRunOptions{}, fmt.Errorf("fingerprint: decode the options of audit run %d: %w", run.Id, err)
		}
	}
	if eval {
		return progress.Eval, nil
	}
	return AuditRunOptions{CountBatchUse: true, WindowSeconds: progress.WindowSeconds}, nil
}

// ErrManualAuditOnLabInstance refuses a plain manual audit on a lab
// instance, which starts evaluation runs only (dr §18, §25).
var ErrManualAuditOnLabInstance = common.NewMessage("Only evaluation runs can be started on a lab instance")

// A manual audit is due a minute after it is queued (dr §18); its own send
// window, in minutes, has the bounds of audit_window_minutes.
const (
	manualAuditStartDelay       int64 = 60
	manualAuditMinWindowMinutes       = 30
	manualAuditMaxWindowMinutes       = 1440
)

// EnqueueManualAudit queues a manual end-to-end audit of the audit target
// targetID (dr §18): a pending e2e run with trigger manual, due a minute
// from now, which the e2e task starts through the same gates as a
// scheduled run. windowMinutes is its send window, 30..1440, or 0 for
// audit_window_minutes. It is refused on a lab instance; whether audits
// are enabled is the caller's check.
func EnqueueManualAudit(targetID int64, windowMinutes int) (int64, error) {
	deps := CurrentDeps()
	if deps.E2ELabOrigin != "" {
		return 0, ErrManualAuditOnLabInstance
	}
	if windowMinutes != 0 && (windowMinutes < manualAuditMinWindowMinutes || windowMinutes > manualAuditMaxWindowMinutes) {
		return 0, common.NewMessage("Field {{field}} must be between {{min}} and {{max}}", map[string]any{
			"field": "window_minutes", "min": int64(manualAuditMinWindowMinutes), "max": int64(manualAuditMaxWindowMinutes)})
	}
	notFound := common.NewMessage(errAuditTargetNotFound, map[string]any{"id": targetID})
	target, err := model.GetFpAuditTarget(targetID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, notFound
	}
	if err != nil {
		return 0, err
	}
	progress := ""
	if windowMinutes > 0 {
		text, err := common.Marshal(map[string]int64{"window_seconds": int64(windowMinutes) * 60})
		if err != nil {
			return 0, err
		}
		progress = string(text)
	}
	run := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: target.ModelKey, AuditTargetId: target.Id,
		Status: model.FpRunStatusPending, ScheduledAt: deps.Now().Unix() + manualAuditStartDelay,
		TriggerKind: model.FpTriggerManual, Progress: progress, LogIndex: model.FpLogIndexNone}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		return model.CreateFpRunTx(tx, run)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, notFound
	}
	if err != nil {
		return 0, err
	}
	return run.Id, nil
}

// errStartRaced reports that the baseline changed between the start's
// preparation and its transaction; the run stays pending for the next tick.
var errStartRaced = errors.New("fingerprint: the audit baseline changed while the run was starting")

// startNotice is a root notice a start sends after its transaction ends.
type startNotice struct {
	kind, subject string
	params        map[string]any
}

// startRefusal refuses a run inside its start transaction: the transaction
// rolls back, then the run is cancelled with reason and the notices are
// sent.
type startRefusal struct {
	reason  string
	notices []startNotice
}

func (r *startRefusal) Error() string { return "fingerprint: audit start refused: " + r.reason }

// refuse is a startRefusal with reason and the given notices.
func refuse(reason string, notices ...startNotice) error {
	return &startRefusal{reason: reason, notices: notices}
}

// StartAuditRun starts a pending e2e or confirm run at now (dr §6.2): one
// transaction in the canonical lock order, every statement through it. It
// locks the model's status row; defers an e2e run behind a pending or
// running confirm of its model; claims the run (pending → running); passes
// the gates (feature, lab rule, end-to-end origin, method, baseline
// freshness and compatibility, a priced reference under USD caps, target,
// evaluation key, log gate 0); draws
// the batches and counts the uses of the KBF and FC ones; finds the audit
// account; plans the run; admits it to the budget, and only then counts the
// LINEUP batch's use, which a refused reference part leaves undrawn; fixes
// the seed; and writes the planned requests and the run's columns. A
// refusal rolls everything back, then cancels the run with its reason in a
// transaction of its own, so a refused run sent nothing; its notice goes
// out after. A pending run whose schedule passed a window ago is cancelled
// missed_schedule.
func StartAuditRun(ctx context.Context, runID, now int64) (StartOutcome, error) {
	run, err := model.GetFpRun(runID)
	if err != nil {
		return StartOutcome{}, err
	}
	if run.Status != model.FpRunStatusPending {
		return StartOutcome{Lost: true}, nil
	}
	if run.Kind != model.FpRunKindE2E && run.Kind != model.FpRunKindConfirm {
		return StartOutcome{}, fmt.Errorf("fingerprint: run %d of kind %s is not an end-to-end audit", run.Id, run.Kind)
	}
	if err := ctx.Err(); err != nil {
		return StartOutcome{}, err
	}
	opts, err := auditRunOptions(run)
	if err != nil {
		common.SysError(common.LogText("fingerprint run %d cannot start: %v", run.Id, err))
		return cancelAtStart(run, &startRefusal{reason: AuditStopInternalError})
	}
	s := operation_setting.GetFingerprintSetting()
	window := auditRunWindow(run, s, opts)
	if run.ScheduledAt > 0 && run.ScheduledAt < now-window {
		return cancelAtStart(run, &startRefusal{reason: AuditGateMissedSchedule})
	}
	key, err := runBaselineKey(model.DB, run)
	if err != nil {
		return StartOutcome{}, err
	}
	prep, err := prepareAuditStart(key, now)
	if err != nil {
		return startFailure(run, err)
	}

	if hold := decodeAuditProgress(run).Recheck; run.Kind == model.FpRunKindConfirm && hold != nil && hold.Outcome == "" {
		// The drift check a held confirm waits for, queued here when none
		// was since its hold (the queue after commit failed). A failure
		// leaves the hold to its time limit.
		outcome, driftRunID, _, err := recheckVerdict(model.DB, *hold, now)
		if err == nil && outcome == "" && driftRunID == 0 {
			_, err = queueRecheckDrift(hold.BaselineID, now)
		}
		if err != nil {
			common.SysError(common.LogText("fingerprint review re-check of baseline %d for confirm run %d could not be queued: %v",
				hold.BaselineID, run.Id, err))
		}
	}
	start := &auditStart{run: run, s: s, deps: CurrentDeps(), now: now, window: window, opts: opts, prep: prep, rand: newSecretRand(),
		skipped: map[string]string{}}
	var out StartOutcome
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		start.tx = tx
		var err error
		if start.status, err = model.LockFpModelStatus(tx, run.ModelKey, model.FpPathE2E); err != nil {
			return err
		}
		current, err := model.GetFpRunTx(tx, run.Id)
		if err != nil {
			return err
		}
		if current.Status != model.FpRunStatusPending {
			out.Lost = true
			return nil
		}
		start.run = current
		if current.Kind == model.FpRunKindE2E {
			deferred, err := start.deferBehindConfirm()
			if err != nil || deferred {
				out.Deferred = deferred
				return err
			}
		}
		if current.Kind == model.FpRunKindConfirm && heldForRecheck(current) {
			return start.awaitRecheck(&out)
		}
		claimed, err := model.ClaimPendingFpRun(tx, current.Id, now)
		if err != nil {
			return err
		}
		if !claimed {
			out.Lost = true
			return nil
		}
		current.Status, current.StartedAt, current.HeartbeatAt = model.FpRunStatusRunning, now, now
		return start.begin()
	})
	var refusal *startRefusal
	if errors.As(err, &refusal) {
		return cancelAtStart(run, refusal)
	}
	if err != nil {
		return startFailure(run, err)
	}
	if out.Lost || out.Deferred || out.Cancelled {
		return out, nil
	}
	out.Started, out.Skipped, out.Admission = true, start.skipped, start.admission
	for _, n := range start.notices {
		if _, err := NotifyRoot(n.kind, n.subject, n.params); err != nil {
			common.SysError(common.LogText("fingerprint %s notice of run %d could not be sent: %v", n.kind, run.Id, err))
		}
	}
	if err := NotifyBudgetOverdraft(start.admission); err != nil {
		common.SysError(common.LogText("fingerprint budget overdraft notice of run %d could not be sent: %v", run.Id, err))
	}
	// dx §2.3: a balance below e2e_low_balance_quota, read in the start
	// transaction, is reported and the run goes on.
	if acc := start.account; acc != nil && start.balanceKnown && s.E2ELowBalanceQuota > 0 && start.balance < s.E2ELowBalanceQuota {
		if _, err := NotifyRoot(NoticeAuditAccountLowBalance, "account:"+strconv.FormatInt(acc.Id, 10),
			map[string]any{"Id": acc.Id, "Quota": start.balance}); err != nil {
			common.SysError(common.LogText("fingerprint audit_account_low_balance notice of run %d could not be sent: %v", run.Id, err))
		}
	}
	return out, nil
}

// startFailure answers a start that failed with err: bad stored JSON (the
// audit baseline's data) cancels the run internal_error, like a running
// run's (dr §20), instead of failing every tick until its window passes;
// any other error is returned for the next tick to retry.
func startFailure(run *model.FpRun, err error) (StartOutcome, error) {
	var stored *storedDataError
	if !errors.As(err, &stored) {
		return StartOutcome{}, err
	}
	common.SysError(common.LogText("fingerprint audit run %d (%s) model %s: its stored data cannot be read", run.Id, run.Kind, run.ModelKey))
	return cancelAtStart(run, &startRefusal{reason: AuditStopInternalError})
}

// cancelAtStart cancels a refused run and sends the refusal's notices.
func cancelAtStart(run *model.FpRun, refusal *startRefusal) (StartOutcome, error) {
	cancelled, err := model.CancelFpRun(run.Id, refusal.reason)
	if err != nil {
		return StartOutcome{}, err
	}
	if !cancelled {
		return StartOutcome{Lost: true}, nil
	}
	for _, n := range refusal.notices {
		if _, err := NotifyRoot(n.kind, n.subject, n.params); err != nil {
			common.SysError(common.LogText("fingerprint %s notice of run %d could not be sent: %v", n.kind, run.Id, err))
		}
	}
	return StartOutcome{Cancelled: true, Reason: refusal.reason}, nil
}

// auditRunWindow is the send window of a run in seconds: channel runs have
// 20 minutes, confirm runs confirm_window_minutes, an evaluation run its
// WindowSeconds when set, and e2e runs audit_window_minutes.
func auditRunWindow(run *model.FpRun, s *operation_setting.FingerprintSetting, opts AuditRunOptions) int64 {
	if run.Kind == model.FpRunKindChannel {
		return channelDiagWindowSeconds
	}
	if run.Kind == model.FpRunKindConfirm {
		return int64(s.ConfirmWindowMinutes) * 60
	}
	if opts.WindowSeconds > 0 {
		return opts.WindowSeconds
	}
	return int64(s.AuditWindowMinutes) * 60
}

// auditStartPrep is what a start reads before its transaction: the
// baseline it expects, its measured token means, its reference's price,
// whether the reference can answer (LINEUP is skipped
// reference_unavailable otherwise), and the expected reference cost of the
// drift checks due on the start's day, which the reference part leaves
// room for (dr §16.3).
type auditStartPrep struct {
	baselineID         int64
	profile            BaselineTokenProfile
	price              Price
	referenceAvailable bool
	driftAhead         Amount
}

func prepareAuditStart(modelKey string, now int64) (auditStartPrep, error) {
	prep, err := prepareStart(modelKey)
	if err != nil {
		return auditStartPrep{}, err
	}
	if prep.driftAhead, err = driftDueAhead(now); err != nil {
		return auditStartPrep{}, err
	}
	return prep, nil
}

// prepareStart is the part of auditStartPrep every audit start reads: the
// baseline, its token means and its reference's price and availability.
func prepareStart(modelKey string) (auditStartPrep, error) {
	baseline, _, err := SelectAuditBaseline(modelKey)
	if err != nil || baseline == nil {
		return auditStartPrep{}, err
	}
	prep := auditStartPrep{baselineID: baseline.Id}
	if prep.profile, err = BaselineTokens(baseline.Id); err != nil {
		return auditStartPrep{}, err
	}
	if prep.price, prep.referenceAvailable, err = baselineReference(baseline); err != nil {
		return auditStartPrep{}, err
	}
	return prep, nil
}

// auditStart is one run's start transaction.
type auditStart struct {
	tx     *gorm.DB
	run    *model.FpRun
	status *model.FpModelStatus
	s      *operation_setting.FingerprintSetting
	deps   Deps
	now    int64
	window int64
	opts   AuditRunOptions
	prep   auditStartPrep
	rand   *mrand.Rand

	origin   E2ETarget
	def      MethodDefinition
	baseline *model.FpBaseline
	data     BaselineData
	target   *model.FpAuditTarget
	// baselineKey is the model key whose baseline, batches and LINEUP pool
	// the run uses (baselineKeyOf its target).
	baselineKey string
	account     *model.FpAuditAccount
	// balance is the quota of the account's user read in the start
	// transaction; balanceKnown is false when the user row is gone, which
	// the executor's row check stops the run for (audit_account_tampered).
	balance      int
	balanceKnown bool
	batches      map[string]*model.FpProbeBatch
	contents     map[string]BatchContent
	skipped      map[string]string
	// fillerReason is why the run has fewer fillers than its ratio asks
	// for ("" when it has them all, or under a method without fillers).
	fillerReason string
	// notices are sent once the started run committed.
	notices []startNotice

	admission Admission
}

// deferBehindConfirm moves an e2e run behind a pending or running confirm
// of its model (dr §6.2 step 2): its start becomes the confirm's window end
// plus 10 to 60 minutes, or the run is refused deferred_past_day when that
// falls past its day. A confirm held for its review re-check holds back no
// e2e run.
func (a *auditStart) deferBehindConfirm() (bool, error) {
	confirms, err := model.ListActiveFpRunsOfModelTx(a.tx, a.run.ModelKey, []string{model.FpRunKindConfirm})
	if err != nil {
		return false, err
	}
	confirms = slices.DeleteFunc(confirms, func(c model.FpRun) bool { return heldForRecheck(&c) })
	if len(confirms) == 0 {
		return false, nil
	}
	confirmWindow := int64(a.s.ConfirmWindowMinutes) * 60
	end := int64(0)
	for _, c := range confirms {
		end = max(end, c.WindowEnd, max(c.ScheduledAt, a.now)+confirmWindow)
	}
	next := end + planDeferMinSeconds + int64(a.rand.Float64()*float64(planDeferMaxSeconds-planDeferMinSeconds))
	day := BudgetDayStart(cmp.Or(a.run.ScheduledAt, a.now))
	if next+a.window > day+budgetDaySeconds {
		return false, refuse(AuditGateDeferredPastDay)
	}
	return true, model.UpdateFpRunTx(a.tx, a.run.Id, map[string]any{"scheduled_at": next})
}

// awaitRecheck is the start of a confirm held for its review re-check, in
// the start transaction under the model's status row lock: it ends the hold
// once the re-check is decided (resolveRecheckTx), cancelling the confirm
// baseline_stale or rescheduling it like the confirm queue, and otherwise
// moves the start recheckPollSeconds ahead. Nothing is claimed.
func (a *auditStart) awaitRecheck(out *StartOutcome) error {
	locked, err := model.LockFpRun(a.tx, a.run.Id)
	if err != nil {
		return err
	}
	outcome, err := resolveRecheckTx(a.tx, locked, a.now)
	switch {
	case err != nil:
		return err
	case outcome == RecheckOutcomeStale:
		out.Cancelled, out.Reason = true, AuditGateBaselineStale
		return nil
	case outcome == "":
		if err := model.UpdateFpRunTx(a.tx, a.run.Id, map[string]any{"scheduled_at": a.now + recheckPollSeconds}); err != nil {
			return err
		}
	}
	out.Deferred = true
	return nil
}

// begin runs the gates and writes the plan of the claimed run.
func (a *auditStart) begin() error {
	run := a.run
	if !a.s.Enabled {
		return refuse(AuditGateDisabled)
	}
	eval := run.TriggerKind == model.FpTriggerEval
	switch {
	case a.deps.E2ELabOrigin != "" && !eval:
		return refuse(AuditGateLabInstance)
	case a.deps.E2ELabOrigin == "" && eval:
		return refuse(AuditGateNotLab)
	}
	var err error
	if a.origin, err = ResolveE2ETarget(a.s, a.deps); err != nil {
		return refuse(AuditGateE2ENotConfigured)
	}
	if a.def, err = activeAuditMethod(a.tx); err != nil {
		if errors.Is(err, ErrAuditIncompatible) {
			return refuse(AuditGateMethodIncompatible)
		}
		return err
	}
	// The target is loaded first because it names the baseline key; its
	// refusal keeps its place in the gate order.
	if run.AuditTargetId > 0 {
		a.target, err = model.GetFpAuditTargetTx(a.tx, run.AuditTargetId)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	a.baselineKey = baselineKeyOf(a.target, run.ModelKey)
	if a.baseline, a.data, err = selectAuditBaseline(a.tx, a.baselineKey); err != nil {
		return err
	}
	if a.baseline == nil {
		return refuse(AuditGateNoBaseline)
	}
	if a.baseline.Id != a.prep.baselineID {
		return errStartRaced
	}
	if !baselineFresh(a.baseline, a.now, a.def.Thresholds) {
		return refuse(AuditGateBaselineStale)
	}
	incompatible := startNotice{NoticeMethodIncompatible, "model:" + a.baselineKey,
		map[string]any{"Model": a.baselineKey, "Version": a.def.Version, "Baseline": a.baseline.Id}}
	if err := auditCompatible(a.tx, a.def, a.data); err != nil {
		if errors.Is(err, ErrAuditIncompatible) {
			return refuse(AuditGateMethodIncompatible, incompatible)
		}
		return err
	}
	l1Strings := a.l1Strings()
	if len(l1Strings) < a.def.Suite.Audit.L1.StringsPerRound {
		return refuse(AuditGateMethodIncompatible, incompatible)
	}
	if referenceUnpriced(a.s, a.prep.price) {
		// The notice is one per reference and names the model whose
		// baseline uses it, which the targets sharing it have in common.
		notice := referenceUnpricedNotice(a.baseline.ReferenceId, a.baselineKey)
		if run.Kind != model.FpRunKindConfirm {
			return refuse(AuditGateReferenceUnpriced, notice)
		}
		a.notices = append(a.notices, notice)
	}
	if a.target == nil || !a.target.Enabled || a.target.ModelKey != run.ModelKey {
		return refuse(AuditGateTargetDisabled)
	}
	if nameInvalidForProtocol(a.target, a.data) {
		return refuse(AuditGateNameInvalidForProtocol)
	}
	if eval && !a.evalKeyRegistered() {
		return refuse(AuditGateEvalKeyMissing)
	}
	if err := a.logGate(nil); err != nil {
		return err
	}
	if err := a.drawBatches(); err != nil {
		return err
	}
	if err := a.logGate(a.itemBatchIDs()); err != nil {
		return err
	}
	group := cmp.Or(a.opts.AuditGroup, auditGroup(a.target))
	if a.account, err = model.GetActiveFpAuditAccountTx(a.tx, group); err != nil {
		return err
	}
	if a.account == nil {
		return refuse(AuditGateAccountMissing, startNotice{NoticeAccountMissing, "group:" + group,
			map[string]any{"Group": group, "Model": run.ModelKey}})
	}
	// dx §2.3: an account whose balance is used up is unfunded; the run
	// stops before any probe, as on a 403 insufficient_user_quota.
	if a.balance, a.balanceKnown, err = model.GetFpAuditAccountBalanceTx(a.tx, a.account.UserId); err != nil {
		return err
	}
	if a.balanceKnown && a.balance <= 0 {
		return refuse(AuditStopAccountUnfunded, startNotice{NoticeAuditAccountUnfunded, "account:" + strconv.FormatInt(a.account.Id, 10),
			map[string]any{"Id": a.account.Id}})
	}
	return a.plan(l1Strings)
}

// l1Strings are the L1 string ids the audit may send: the method's strings
// without the e2e exclusions, among those the baseline measured.
func (a *auditStart) l1Strings() []string {
	var ids []string
	for _, s := range a.def.Suite.L1.Strings {
		if slices.Contains(a.def.Suite.Audit.L1.ExcludeOnE2E, s.ID) {
			continue
		}
		if _, ok := a.data.L1.Vector[s.ID]; ok {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// evalKeyRegistered reports whether the evaluation run's scenario
// (trigger_ref eval:<scenario>) has a key in the method's audit.evaluation.
func (a *auditStart) evalKeyRegistered() bool {
	scenario, ok := strings.CutPrefix(a.run.TriggerRef, evalTriggerRefPrefix)
	return ok && evalKeysCover(a.def.Suite.Audit.Evaluation, scenario)
}

// logGate is gate 0 (dr §6.2 step 4): the log can back the audit with the
// method version, the baseline and the batches; log_not_ready otherwise.
func (a *auditStart) logGate(batchIDs []string) error {
	_, err := AuditLogRefs(a.tx, a.def.Version, a.baseline.Id, batchIDs)
	if errors.Is(err, ErrAuditNotLoggable) {
		return refuse(AuditGateLogNotReady)
	}
	return err
}

// drawBatches draws the run's KBF, FC and LINEUP batches (dr §6.3), counts
// the uses of the KBF and FC ones and opens their contents in memory. The
// LINEUP batch is only held: its use is counted once the reference part is
// admitted (plan). An e2e audit needs two eligible batches on each required
// layer (bank_low otherwise); a confirm leaves out the batches of the
// review, omits a layer with none left, and needs MinValidLayers scored
// layers (no_fresh_batches).
func (a *auditStart) drawBatches() error {
	a.batches, a.contents = map[string]*model.FpProbeBatch{}, map[string]BatchContent{}
	confirm := a.run.Kind == model.FpRunKindConfirm
	var exclude map[string]bool
	if confirm {
		var err error
		if exclude, err = a.confirmExclusion(); err != nil {
			return err
		}
	}
	scored := 0
	for _, layer := range []string{LayerKBF, LayerFC} {
		candidates, err := a.candidates(layer)
		if err != nil {
			return err
		}
		eligible := eligibleBatches(candidates, a.def.Suite.Bank, exclude, a.now)
		if !confirm && eligible < auditBatchMinPerLayer {
			return a.refuseBankLow(layer, candidates)
		}
		batch, err := a.drawBatch(candidates, exclude, a.opts.CountBatchUse)
		if err != nil {
			return err
		}
		if batch == nil {
			if !confirm {
				return a.refuseBankLow(layer, candidates)
			}
			a.skipped[layer] = AuditSkipNoFreshBatch
			continue
		}
		if err := a.open(layer, batch); err != nil {
			return err
		}
		scored++
	}
	if err := a.drawLineup(exclude); err != nil {
		return err
	}
	if _, ok := a.batches[LayerLineup]; ok && a.def.Suite.Audit.Lineup.Evidence == AuditModeScored {
		scored++
	}
	if confirm && scored < a.def.Thresholds.MinValidLayers {
		return refuse(AuditGateNoFreshBatches, startNotice{NoticeConfirmUnresolved, "model:" + a.run.ModelKey,
			map[string]any{"Model": a.run.ModelKey, "Run": a.run.Id, "Attempts": a.status.ConfirmAttempts}})
	}
	return nil
}

// candidates are the batches the run may draw for layer. A run that does
// not count batch uses (a lab evaluation run, dr §26.1) sees them with their
// uses left out: it needs active batches only.
func (a *auditStart) candidates(layer string) ([]model.FpProbeBatch, error) {
	candidates, err := auditBatchCandidates(a.tx, a.baselineKey, layer, a.data)
	if err != nil || a.opts.CountBatchUse {
		return candidates, err
	}
	for i := range candidates {
		candidates[i].Uses = 0
	}
	return candidates, nil
}

// drawLineup holds the LINEUP batch in strict mode, drawn from the reviewed
// batches with enough sessions for the turns and spares, without counting
// its use. The layer is skipped when the reference cannot answer.
func (a *auditStart) drawLineup(exclude map[string]bool) error {
	if !a.def.Suite.Lineup.Enabled {
		a.skipped[LayerLineup] = AuditSkipStrictOff
		return nil
	}
	if !a.prep.referenceAvailable {
		a.skipped[LayerLineup] = AuditSkipReferenceUnavailable
		return nil
	}
	candidates, err := a.candidates(LayerLineup)
	if err != nil {
		return err
	}
	need := a.def.Suite.Lineup.Turns + a.def.Suite.Audit.Lineup.SpareTurns
	candidates = slices.DeleteFunc(candidates, func(b model.FpProbeBatch) bool { return b.ItemCount < need })
	batch, err := a.drawBatch(candidates, exclude, false)
	if err != nil {
		return err
	}
	if batch == nil {
		a.skipped[LayerLineup] = AuditSkipNoLineupPool
		return nil
	}
	return a.open(LayerLineup, batch)
}

// drawBatch draws one candidate, locks its row and checks it is still
// eligible; with count it also counts the use (IncrementFpProbeBatchUses).
// A batch that is no longer eligible (another run took its last use) is
// excluded and the draw repeated, at most auditBatchMaxDraws times. It
// returns the locked batch with its content, or nil when none could be
// drawn.
func (a *auditStart) drawBatch(candidates []model.FpProbeBatch, exclude map[string]bool, count bool) (*model.FpProbeBatch, error) {
	excluded := maps.Clone(exclude)
	if excluded == nil {
		excluded = map[string]bool{}
	}
	bank := a.def.Suite.Bank
	for range auditBatchMaxDraws {
		picked, ok := SelectBatch(candidates, bank.MaxUses, bank.MaxDays, excluded, a.now, a.rand)
		if !ok {
			return nil, nil
		}
		batch, err := model.LockFpProbeBatch(a.tx, picked.BatchId)
		if err != nil {
			return nil, err
		}
		locked := *batch
		if !a.opts.CountBatchUse {
			locked.Uses = 0
		}
		if BatchEligible(locked, bank.MaxUses, bank.MaxDays, a.now) {
			if !count {
				return batch, nil
			}
			granted, err := IncrementFpProbeBatchUses(a.tx, batch.BatchId)
			if err != nil {
				return nil, err
			}
			if granted {
				batch.Uses++
				return batch, nil
			}
		}
		excluded[picked.BatchId] = true
	}
	return nil, nil
}

// open opens a drawn batch's content in memory and keeps it for the plan.
func (a *auditStart) open(layer string, batch *model.FpProbeBatch) error {
	content, err := OpenBatch(batch)
	if err != nil {
		return err
	}
	a.batches[layer], a.contents[layer] = batch, content
	return nil
}

// refuseBankLow refuses the start bank_low with the notice of a layer with
// too few eligible batches: how many are left and the days they last at the
// audit rate of every target sharing the baseline (bankLevel). The notice
// names the baseline key, so the targets sharing a bank send one notice.
func (a *auditStart) refuseBankLow(layer string, candidates []model.FpProbeBatch) error {
	rate, err := baselineAuditRate(a.tx, a.def, a.s, a.baselineKey)
	if err != nil {
		return err
	}
	eligible, days := bankLevel(candidates, a.def.Suite.Bank, rate, a.now)
	return refuse(AuditGateBankLow, startNotice{NoticeBankLow, "bank:" + layer + ":" + a.baselineKey, map[string]any{
		"Model": a.baselineKey, "Layer": layer, "Eligible": eligible, "Days": days}})
}

// confirmExclusion is the batches a confirm must not reuse (dr §6.3):
// during an open review the review's batch set (judge.Review), otherwise
// the batches of the model's latest decided run.
func (a *auditStart) confirmExclusion() (map[string]bool, error) {
	exclude := map[string]bool{}
	review, _, err := confirmReview(a.tx, a.status, a.now)
	if err != nil {
		return nil, err
	}
	if review.Open {
		for _, id := range review.BatchIDs {
			exclude[id] = true
		}
		return exclude, nil
	}
	latest, err := model.GetLatestFpRunForStateTx(a.tx, a.run.ModelKey, model.FpPathE2E)
	if err != nil || latest == nil {
		return exclude, err
	}
	ids, err := runBatchIDs(latest)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		exclude[id] = true
	}
	return exclude, nil
}

// itemBatchIDs are the run's item-bearing batches (fp_runs.batch_ids), in
// layer order.
func (a *auditStart) itemBatchIDs() []string {
	ids := []string{}
	for _, layer := range []string{LayerKBF, LayerFC, LayerLineup} {
		if b, ok := a.batches[layer]; ok {
			ids = append(ids, b.BatchId)
		}
	}
	return ids
}

// plan plans the run, admits it to the budget, settles the LINEUP batch
// (its use counted when the reference part is admitted; dropped with the
// LINEUP and L0 slots otherwise, the fillers then fitted to the probe
// requests left), fixes the seed and writes the run.
func (a *auditStart) plan(l1Strings []string) error {
	run, suite := a.run, *a.def.Suite.Audit
	in := PlanInput{Kind: run.Kind, Start: a.now, Window: a.window, L1Strings: l1Strings, L1Rounds: a.def.Suite.L1.AuditRounds,
		StreamShare: suite.Schedule.StreamShare}
	if content, ok := a.contents[LayerKBF]; ok {
		items, err := content.KBFItems()
		if err != nil {
			return err
		}
		for _, item := range items {
			in.KBFItems = append(in.KBFItems, item.ID)
		}
		in.KBFRounds = a.def.Suite.KBF.AuditRounds
	}
	if content, ok := a.contents[LayerFC]; ok {
		questions, err := content.FCQuestions()
		if err != nil {
			return err
		}
		for _, q := range questions {
			in.FCQuestions = append(in.FCQuestions, q.ID)
		}
		in.FCSamples = a.def.Suite.FC.AuditSamples
	}
	spec := AuditedSpec(a.data, a.target)
	lineupInput := 0.0
	if content, ok := a.contents[LayerLineup]; ok {
		sessions, err := content.LineupSessions()
		if err != nil {
			return err
		}
		var picks []LineupPick
		if picks, lineupInput, err = pickLineupTurns(sessions, a.def.Suite.Lineup.Turns+suite.Lineup.SpareTurns, spec, suite, a.rand); err != nil {
			return err
		}
		in.Lineup = picks
	}
	if L0Applies(suite.L0, a.data) {
		in.L0 = true
	} else {
		a.skipped[LayerL0] = AuditSkipVendorUnsupported
	}
	counts := FillerLayerCounts{L1: in.L1Rounds * suite.L1.StringsPerRound, KBF: len(in.KBFItems) * in.KBFRounds,
		FC: len(in.FCQuestions) * in.FCSamples, Lineup: max(len(in.Lineup)-suite.Lineup.SpareTurns, 0)}
	if in.L0 {
		counts.L0 = 1
	}
	var err error
	if in.Fillers, err = a.fillers(counts, spec); err != nil {
		return err
	}
	rows, err := BuildAuditPlan(in, suite, a.rand)
	if err != nil {
		return err
	}

	prof := a.prep.profile
	prof.LineupIn = lineupInput
	refs := a.def.Suite.Lineup.References
	needsRef := func(r model.FpRunRequest) bool { return r.Layer == LayerLineup || r.Layer == LayerL0 }
	// Without its reference part the run sends no LINEUP or L0 request, so
	// its fillers are those of the probe requests left: round(filler_ratio
	// × their number) of the reserved ones, each with an output limit drawn
	// again from them. The other reserved items are burned.
	noRef := slices.DeleteFunc(slices.Clone(rows), needsRef)
	if rule := suite.FillerRule; rule != nil && len(in.Fillers) > 0 {
		left := counts
		left.Lineup, left.L0 = 0, 0
		limits := FillerLimits(left, spec.Limits, rule.MaxOutputTokens, min(len(in.Fillers), FillerCount(a.s.FillerRatio, left.total())), a.rand)
		kept := noRef[:0]
		for _, r := range noRef {
			if r.SlotRole == model.FpSlotRoleFiller {
				if len(limits) == 0 {
					continue
				}
				r.Round, limits = limits[0], limits[1:]
			}
			kept = append(kept, r)
		}
		noRef = kept
	}
	var est RunEstimate
	est.Expected, est.Worst, est.RefExpected, est.RefWorst = EstimateRun(rows, prof, a.data.Profile.Limits, refs, a.prep.price)
	est.NoRefExpected, est.NoRefWorst, _, _ = EstimateRun(noRef, prof, a.data.Profile.Limits, refs, a.prep.price)
	est.RefAhead = a.prep.driftAhead
	run.BudgetLine = BudgetLineOf(run.Kind)
	if a.admission, err = AdmitRun(a.tx, run, est); err != nil {
		return err
	}
	if !a.admission.Admitted {
		return refuse(AuditGateBudget)
	}
	lineup, held := a.batches[LayerLineup]
	switch {
	case !a.admission.RefAdmitted:
		rows = noRef
		for i := range rows {
			rows[i].Seq = i + 1
		}
		delete(a.batches, LayerLineup)
		delete(a.contents, LayerLineup)
		for _, layer := range []string{LayerLineup, LayerL0} {
			if _, skipped := a.skipped[layer]; !skipped {
				a.skipped[layer] = AuditSkipBudget
			}
		}
	case held && a.opts.CountBatchUse:
		granted, err := IncrementFpProbeBatchUses(a.tx, lineup.BatchId)
		if err != nil {
			return err
		}
		if !granted {
			return fmt.Errorf("fingerprint: the held LINEUP batch %s of run %d has no use left", lineup.BatchId, run.Id)
		}
	}
	for i := range rows {
		rows[i].RunId = run.Id
	}
	if err := model.InsertFpRunRequests(a.tx, rows); err != nil {
		return err
	}
	planHash, err := AuditPlanHash(rows, a.now)
	if err != nil {
		return err
	}
	batchIDs := a.itemBatchIDs()
	roots := make([]string, 0, len(batchIDs))
	for _, layer := range []string{LayerKBF, LayerFC, LayerLineup} {
		if b, ok := a.batches[layer]; ok {
			roots = append(roots, b.MerkleRoot)
		}
	}
	return a.write(rows, AuditSeed(run.Id, roots, a.now), planHash, batchIDs, spec)
}

// fillers reserves the run's fillers in the start transaction (before its
// admission, so a refusal rolls the cursors back) and draws their output
// limits: round(filler_ratio × probe requests) of them when the method has
// a filler rule, the source is the corpora and the ratio is positive; an
// evaluation run has none unless its scenario is probe_aware, which takes
// its full count or is refused fillers_unavailable. A shortfall is kept in
// fillerReason, and a shortage of items queues the fillers_unavailable
// notice.
func (a *auditStart) fillers(counts FillerLayerCounts, spec AuditRequestSpec) ([]FillerSlot, error) {
	rule := a.def.Suite.Audit.FillerRule
	if rule == nil {
		return nil, nil
	}
	n := FillerCount(a.s.FillerRatio, counts.total())
	eval := a.run.TriggerKind == model.FpTriggerEval
	probeAware := eval && evalScenarioBase(strings.TrimPrefix(a.run.TriggerRef, evalTriggerRefPrefix)) == evalScenarioProbeAware
	switch {
	case eval && !probeAware:
		return nil, nil
	case a.deps.Fillers == nil || a.s.FillerSource != operation_setting.FingerprintFillerSourceCorpus:
		a.fillerReason = FillersSourceOff
	case n == 0:
		a.fillerReason = FillersRatioZero
	}
	if a.fillerReason != "" {
		if probeAware {
			return nil, refuse(AuditGateFillersUnavailable)
		}
		return nil, nil
	}
	ids, reason, err := a.deps.Fillers.Reserve(a.tx, n, a.s.FillerCorpusVersion, a.rand)
	if err != nil {
		return nil, err
	}
	if len(ids) < n && probeAware {
		return nil, refuse(AuditGateFillersUnavailable)
	}
	a.fillerReason = reason
	if fillerShortage(reason) {
		a.notices = append(a.notices, startNotice{NoticeFillersUnavailable, "fillers", map[string]any{"Reason": reason}})
	}
	limits := FillerLimits(counts, spec.Limits, rule.MaxOutputTokens, len(ids), a.rand)
	slots := make([]FillerSlot, len(limits))
	for i := range slots {
		slots[i] = FillerSlot{ProbeID: ids[i], MaxTokens: limits[i]}
	}
	return slots, nil
}

// write stores the started run's columns and its start record.
func (a *auditStart) write(rows []model.FpRunRequest, seed uint64, planHash string, batchIDs []string, spec AuditRequestSpec) error {
	suite := a.def.Suite.Audit
	fillers := 0
	for _, r := range rows {
		if r.SlotRole == model.FpSlotRoleFiller {
			fillers++
		}
	}
	record := AuditRecord{
		Version: AuditRecordVersionV1, Seed: FormatAuditSeed(seed), PlanHash: planHash,
		WindowStart: a.now, WindowEnd: a.now + a.window, Protocol: spec.Protocol,
		Modes:    AuditModes{L1: suite.L1.Evidence, Lineup: suite.Lineup.Evidence, L0: suite.L0.Evidence},
		Requests: AuditRequestStats{Planned: len(rows), Fillers: fillers},
		Budget:   &AuditBudget{Reserved: a.admission.Reserved, RefReserved: a.admission.RefReserved},
	}
	if len(a.skipped) > 0 {
		record.Skipped = a.skipped
	}
	if a.fillerReason != "" {
		record.Notes = append(record.Notes, "fillers: "+a.fillerReason)
	}
	recordText, err := common.Marshal(record)
	if err != nil {
		return err
	}
	batchText, err := common.Marshal(batchIDs)
	if err != nil {
		return err
	}
	progress := map[string]any{"planned": len(rows)}
	if a.run.TriggerKind == model.FpTriggerEval {
		progress["eval"] = a.opts
	}
	// The triggers that joined the pending confirm, and its review
	// re-check, stay with the run.
	stored := decodeAuditProgress(a.run)
	if len(stored.Joined) > 0 {
		progress["joined"] = stored.Joined
	}
	if stored.Recheck != nil {
		progress["recheck"] = stored.Recheck
	}
	progressText, err := common.Marshal(progress)
	if err != nil {
		return err
	}
	return model.UpdateFpRunTx(a.tx, a.run.Id, map[string]any{
		"window_end":     a.now + a.window,
		"seed":           FormatAuditSeed(seed),
		"plan_hash":      planHash,
		"batch_ids":      string(batchText),
		"baseline_id":    a.baseline.Id,
		"reference_id":   a.baseline.ReferenceId,
		"method_version": a.def.Version,
		"user_id":        a.account.UserId,
		"target_host":    a.origin.Host(),
		"network_policy": string(a.origin.Policy),
		"progress":       string(progressText),
		"layer_results":  string(recordText),
	})
}

// pickLineupTurns picks n distinct sessions with crypto randomness and a
// turn of each uniform on 2..N (dr §7.4), and returns the mean input
// estimate of their audited requests.
func pickLineupTurns(sessions []LineupSession, n int, spec AuditRequestSpec, suite AuditSuite, r *mrand.Rand) ([]LineupPick, float64, error) {
	if len(sessions) < n {
		return nil, 0, fmt.Errorf("fingerprint: a LINEUP batch of %d sessions cannot give %d turns", len(sessions), n)
	}
	order := r.Perm(len(sessions))[:n]
	picks := make([]LineupPick, n)
	var input float64
	for i, idx := range order {
		s := sessions[idx]
		picks[i] = LineupPick{SessionID: s.ID, Turn: 2 + r.IntN(len(s.Turns)-1)}
		req, err := LineupRequest(spec, suite, s, picks[i].Turn, false)
		if err != nil {
			return nil, 0, err
		}
		in, _ := worstCaseTokens(req)
		input += float64(in)
	}
	return picks, input / float64(n), nil
}
