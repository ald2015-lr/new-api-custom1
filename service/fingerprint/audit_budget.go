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
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// The budget ledger of the audits (dr §16; spec §11.3). Every call records
// its tokens and booked USD; runs reserve their expected cost at start,
// grow the reservation in chunks while they send, and settle the actual
// spend into their pool's day row at finalize. The caps are in USD by
// default (decision 4: budget_unit usd, UTC days), with the token budgets
// as optional second caps; CurrentBudgetCaps is the single switch. The
// booked USD of a call is its tokens at the list prices of the run's
// baseline reference (the worst case when usage is missing); on the
// reference side and in registration runs the cost the router reported
// counts when it is higher (ReferenceChargeOf, answerCost), never on the
// audited side, whose response the audited channel controls. It is neither
// a provider invoice nor the site's price to the audit account. The ledger
// is the feature's own accounting of upstream cost; it never touches user
// quota.

const (
	// budgetDaySeconds is the length of a budget day (UTC, decided).
	budgetDaySeconds int64 = 24 * 3600
	// Daily token caps under budget_unit tokens when the token budget
	// setting is 0, so that a pool is never uncapped (the defaults before
	// the USD caps).
	budgetTokensUnitE2ECap       int64 = 3_000_000
	budgetTokensUnitReferenceCap int64 = 500_000
	// budgetExtendShare is the size of a reservation extension, as a share
	// of the reservation the run was admitted with (dr §16.4).
	budgetExtendShare = 0.25
	// baselineTokensTTL is how long a baseline's measured token means are
	// cached.
	baselineTokensTTL = time.Hour
	// Input estimates of a request whose layer the registration did not
	// measure: a short probe, and a LINEUP history (several turns).
	budgetInputFallback       = 128
	budgetLineupInputFallback = 2048
	// A filler's input estimate and the mean of its expected output.
	budgetFillerInputFallback = 300
	budgetFillerOutputMean    = 400
)

// Budget sides of a request: the audited side (the e2e or channel path) or
// the reference.
const (
	BudgetSideAudited   = "audited"
	BudgetSideReference = "reference"
)

// errBudgetUnknownSide reports a side other than BudgetSideAudited and
// BudgetSideReference.
var errBudgetUnknownSide = errors.New("fingerprint: unknown budget side")

// Amount is a spend in both units.
type Amount struct {
	Tokens int64   `json:"tokens"`
	USD    float64 `json:"usd"`
}

// Add is a + b.
func (a Amount) Add(b Amount) Amount {
	return Amount{Tokens: a.Tokens + b.Tokens, USD: a.USD + b.USD}
}

// IsZero reports whether both units are 0.
func (a Amount) IsZero() bool { return a.Tokens == 0 && a.USD == 0 }

// minAmount is the smaller value in each unit.
func minAmount(a, b Amount) Amount {
	return Amount{Tokens: min(a.Tokens, b.Tokens), USD: min(a.USD, b.USD)}
}

// scaleAmount is a × f, tokens rounded up.
func scaleAmount(a Amount, f float64) Amount {
	return Amount{Tokens: int64(math.Ceil(float64(a.Tokens) * f)), USD: a.USD * f}
}

// BudgetCaps are the daily caps of the e2e and reference pools, in the
// budget unit Unit (budget_unit). A zero unit is not capped.
type BudgetCaps struct {
	Unit           string
	E2E, Reference Amount
	// Quick is the cap of the quick-check pool in both units whatever Unit
	// says: quick_check_daily_usd_budget and quick_check_daily_token_budget
	// (0 taking 300,000). The token cap bounds the checks whose price is
	// unknown, the only ones the pool's token counters hold; a priced check
	// fits the USD cap alone (quickPoolCap, quickPoolAmount).
	Quick Amount
}

// budgetQuickTokensCap is the quick pool's token cap when the setting is 0.
const budgetQuickTokensCap int64 = 300_000

// CurrentBudgetCaps are the caps in force (decision 4). Under budget_unit
// usd: the USD caps daily_e2e_usd_budget and daily_reference_usd_budget,
// and the token budgets as second caps where they are above 0. Under
// tokens: the token budgets only, a budget of 0 taking 3,000,000 (e2e) or
// 500,000 (reference), so a pool is never uncapped. fits, overdraft, the
// request guard and the reservation extensions enforce every nonzero unit.
func CurrentBudgetCaps(s *operation_setting.FingerprintSetting) BudgetCaps {
	caps := BudgetCaps{
		Unit:      operation_setting.FingerprintBudgetUnitUSD,
		E2E:       Amount{Tokens: int64(max(s.DailyE2ETokenBudget, 0)), USD: s.DailyE2EUSDBudget},
		Reference: Amount{Tokens: int64(max(s.DailyReferenceTokenBudget, 0)), USD: s.DailyReferenceUSDBudget},
	}
	if s.BudgetUnit == operation_setting.FingerprintBudgetUnitTokens {
		caps.Unit = s.BudgetUnit
		caps.E2E = Amount{Tokens: cmp.Or(caps.E2E.Tokens, budgetTokensUnitE2ECap)}
		caps.Reference = Amount{Tokens: cmp.Or(caps.Reference.Tokens, budgetTokensUnitReferenceCap)}
	}
	caps.Quick = Amount{Tokens: cmp.Or(int64(max(s.QuickCheckDailyTokenBudget, 0)), budgetQuickTokensCap), USD: s.QuickCheckDailyUSDBudget}
	return caps
}

// referenceUnpriced reports whether USD caps are in force and the list
// price of the run's baseline reference is 0 on a side, which is also how
// a deleted reference reads (baselineReference): every USD amount booked at
// that price would be 0, so the caps would not hold. An e2e audit, a
// channel diagnosis and a drift check are refused reference_unpriced; a
// confirm runs with the notice.
func referenceUnpriced(s *operation_setting.FingerprintSetting, price Price) bool {
	return s.BudgetUnit != operation_setting.FingerprintBudgetUnitTokens && (price.InPerM <= 0 || price.OutPerM <= 0)
}

// referenceUnpricedNotice is the reference_unpriced notice of a run of
// modelKey whose baseline reference is referenceID.
func referenceUnpricedNotice(referenceID int64, modelKey string) startNotice {
	return startNotice{NoticeReferenceUnpriced, "reference:" + strconv.FormatInt(referenceID, 10),
		map[string]any{"Reference": referenceID, "Model": modelKey}}
}

// fits reports whether spent + reserved + x stays within scale × cap in
// every unit the cap sets (a zero unit is not capped).
func fits(spent, reserved, x, cap Amount, scale float64) bool {
	total := spent.Add(reserved).Add(x)
	if cap.Tokens > 0 && float64(total.Tokens) > math.Floor(float64(cap.Tokens)*scale) {
		return false
	}
	if cap.USD > 0 && total.USD > cap.USD*scale+1e-9 {
		return false
	}
	return true
}

// BudgetDayStart is the start of the UTC budget day holding t.
func BudgetDayStart(t int64) int64 {
	return t - ((t%budgetDaySeconds)+budgetDaySeconds)%budgetDaySeconds
}

// BudgetDayName names a budget day in notice subjects: YYYY-MM-DD (UTC).
func BudgetDayName(dayStart int64) string {
	return time.Unix(dayStart, 0).UTC().Format(time.DateOnly)
}

// BudgetLineOf is the budget line of a run kind; "" for kinds without one
// (registration runs settle into the registration pool on their own line).
func BudgetLineOf(kind string) string {
	switch kind {
	case model.FpRunKindE2E:
		return model.FpBudgetLineE2E
	case model.FpRunKindConfirm:
		return model.FpBudgetLineConfirm
	case model.FpRunKindChannel:
		return model.FpBudgetLineChannelDiag
	case model.FpRunKindDrift:
		return model.FpBudgetLineDrift
	}
	return ""
}

// BaselineTokenProfile are the token means one request of each layer used
// at the baseline's registration (its own rows, reported usage only); 0
// means not measured. Input and output are kept apart because the pools
// price them apart. LINEUP has no registration rows: LineupIn comes from the
// run's sessions when known.
type BaselineTokenProfile struct {
	L1In, L1Out   float64
	KBFIn, KBFOut float64
	FCIn, FCOut   float64
	L0In, L0Out   float64
	LineupIn      float64
}

// baselineTokensCache holds BaselineTokens results for baselineTokensTTL.
var baselineTokensCache sync.Map // int64 -> baselineTokensEntry

type baselineTokensEntry struct {
	profile BaselineTokenProfile
	at      time.Time
}

// BaselineTokens are the measured token means of the baseline's
// registration run (dr §16.2), cached for an hour. The measured means are
// used rather than the plan estimator, which overstates about six times.
func BaselineTokens(baselineID int64) (BaselineTokenProfile, error) {
	now := CurrentDeps().Now()
	if cached, ok := baselineTokensCache.Load(baselineID); ok {
		entry := cached.(baselineTokensEntry)
		if now.Sub(entry.at) < baselineTokensTTL && !now.Before(entry.at) {
			return entry.profile, nil
		}
	}
	baseline, err := model.GetFpBaseline(baselineID)
	if err != nil {
		return BaselineTokenProfile{}, err
	}
	var rows []model.FpProbeResult
	if baseline.RegistrationRunId > 0 {
		if rows, err = model.ListFpProbeResults(baseline.RegistrationRunId, "", ""); err != nil {
			return BaselineTokenProfile{}, err
		}
	}
	profile := baselineTokenMeans(rows)
	baselineTokensCache.Store(baselineID, baselineTokensEntry{profile: profile, at: now})
	return profile, nil
}

// baselineTokenMeans averages the reported tokens of the reference's own
// rows per layer: substitute and generation rows are left out, and so are
// rows without reported usage (FpTokensMissing) and count-endpoint rows
// (no output).
func baselineTokenMeans(rows []model.FpProbeResult) BaselineTokenProfile {
	type mean struct {
		in, out   float64
		nIn, nOut int
	}
	means := map[string]*mean{}
	own := []string{sourceTarget, sourceSelf, sourceFresh, sourceFCDerivation, sourceFCReference, sourceFCHoldout}
	for _, row := range rows {
		if !slices.Contains(own, row.Source) || strings.HasPrefix(row.Source, sourceSubstitute) {
			continue
		}
		m := means[row.Layer]
		if m == nil {
			m = &mean{}
			means[row.Layer] = m
		}
		if row.InputTokens > 0 {
			m.in += float64(row.InputTokens)
			m.nIn++
		}
		if row.OutputTokens > 0 {
			m.out += float64(row.OutputTokens)
			m.nOut++
		}
	}
	get := func(layer string) (float64, float64) {
		m := means[layer]
		if m == nil {
			return 0, 0
		}
		var in, out float64
		if m.nIn > 0 {
			in = m.in / float64(m.nIn)
		}
		if m.nOut > 0 {
			out = m.out / float64(m.nOut)
		}
		return in, out
	}
	var p BaselineTokenProfile
	p.L1In, p.L1Out = get(LayerL1)
	p.KBFIn, p.KBFOut = get(LayerKBF)
	p.FCIn, p.FCOut = get(LayerFC)
	p.L0In, p.L0Out = get(LayerL0)
	return p
}

// RunEstimate is the expected and worst cost of a run's plan on each side,
// and what the admission rules count ahead of it on the same day: the
// pending scheduled e2e audits (for channel diagnosis, which is paused
// first) and the drift checks due (for an e2e audit's reference part).
// NoRefExpected and NoRefWorst are the audited side's cost without the
// slots that need the reference (LINEUP and L0): what an e2e audit reserves
// when its reference part is refused and those slots are dropped. A caller
// whose plan has a reference part sets them.
type RunEstimate struct {
	Expected, Worst           Amount
	RefExpected, RefWorst     Amount
	NoRefExpected, NoRefWorst Amount
	Ahead, RefAhead           Amount
}

// EstimateRun is the expected and worst cost of planned rows (dr §16.2):
// input from the measured means (a fixed estimate where unmeasured),
// expected output the measured mean (half the layer's output limit where
// unmeasured; LINEUP always), worst output the limit. Conditional rows count
// toward the worst case only. A LINEUP turn adds refs reference calls and an
// L0 check up to two further mints and one short paid replay on the
// reference (its counts are free). A filler's limit is its Round (the
// max_tokens it is sent with), its input budgetFillerInputFallback and its
// expected output min(limit, 400). Both sides are priced at price, the
// baseline reference's list price.
func EstimateRun(slots []model.FpRunRequest, prof BaselineTokenProfile, limits OutputLimits, refs int, price Price) (expected, worst, refExpected, refWorst Amount) {
	cost := func(in, out float64) Amount {
		tokens := int64(math.Ceil(in)) + int64(math.Ceil(out))
		return Amount{Tokens: tokens, USD: (math.Ceil(in)*price.InPerM + math.Ceil(out)*price.OutPerM) / 1e6}
	}
	or := func(v, fallback float64) float64 {
		if v > 0 {
			return v
		}
		return fallback
	}
	for _, slot := range slots {
		if slot.ParentSeq != 0 {
			continue
		}
		var in, out, limit float64
		switch slot.Layer {
		case LayerL1:
			limit = float64(limits.FC)
			in, out = or(prof.L1In, budgetInputFallback), or(prof.L1Out, limit/2)
		case LayerKBF:
			limit = float64(limits.KBF)
			in, out = or(prof.KBFIn, budgetInputFallback), or(prof.KBFOut, limit/2)
		case LayerLineup:
			limit = float64(limits.Lineup)
			in, out = or(prof.LineupIn, budgetLineupInputFallback), limit/2
		case LayerL0:
			limit = l0MintMaxTokens
			in, out = or(prof.L0In, budgetInputFallback), or(prof.L0Out, limit/2)
		case LayerFiller:
			limit = float64(slot.Round)
			in, out = budgetFillerInputFallback, min(limit, budgetFillerOutputMean)
		default: // FC
			limit = float64(limits.FC)
			in, out = or(prof.FCIn, budgetInputFallback), or(prof.FCOut, limit/2)
		}
		slotWorst := cost(in, limit)
		var ref, refW Amount
		switch slot.Layer {
		case LayerLineup:
			ref = scaleAmount(cost(in, limit/2), float64(refs))
			refW = scaleAmount(cost(in, limit), float64(refs))
		case LayerL0:
			// Up to len(effort ladder) mints; the replay resends the
			// history with the minted items.
			slotWorst = scaleAmount(slotWorst, float64(len(l0EffortLadder)))
			ref = cost(in+out, l0ReplayMaxTokens)
			refW = cost(in+limit, l0ReplayMaxTokens)
		}
		worst, refWorst = worst.Add(slotWorst), refWorst.Add(refW)
		if !slot.Conditional {
			expected, refExpected = expected.Add(cost(in, out)), refExpected.Add(ref)
		}
	}
	return expected, worst, refExpected, refWorst
}

// reservationOf is the reservation of an estimate: min(worst, expected ×
// budget_reserve_factor).
func reservationOf(expected, worst Amount, factor float64) Amount {
	return minAmount(worst, scaleAmount(expected, max(factor, 1)))
}

// Admission is what AdmitRun decided for a run.
type Admission struct {
	// Admitted: the run may start. False refuses it with reason budget
	// (e2e, channel diagnosis) or postpones it (drift).
	Admitted bool
	// RefAdmitted: the reference part was admitted. An e2e audit whose
	// reference part is refused starts without its LINEUP and L0 slots.
	RefAdmitted bool
	// Reserved and RefReserved are the reservations taken.
	Reserved, RefReserved Amount
	// DayStart and Line are the budget day and line the run is charged to.
	DayStart int64
	Line     string
	// Overdraft is how far an always-admitted confirm went over the e2e cap
	// (zero when it did not): the budget_confirm_overdraft notice, sent
	// after commit.
	Overdraft Amount
	// RefOverdraft is how far an always-admitted review re-check went over
	// the reference cap: the same notice, of the reference pool.
	RefOverdraft Amount
}

// AdmitRun admits a starting run in tx (dr §16.3; spec §11.3), after the
// run row and its batches in the canonical lock order: it locks the e2e pool
// row, then the reference pool row, of the UTC budget day of the run's
// start, and reserves min(worst, expected × budget_reserve_factor) on each
// side it admits. Of the reference pool, a confirm and a review re-check
// (a drift check with trigger review_recheck) are always admitted, any other
// drift check while it fits, and an e2e audit's reference part while it
// fits with the drift checks due (est.RefAhead); an e2e audit whose
// reference part is refused is weighed and reserved without its LINEUP and
// L0 slots (est.NoRefExpected, est.NoRefWorst). Of the e2e pool, after the
// confirm reserve:
//   - channel diagnosis is admitted only if the pending scheduled audits of
//     the day (est.Ahead) still fit: it is paused first;
//   - an e2e audit is admitted while it fits;
//   - a confirm is always admitted ("复核永远优先"), with an overdraft
//     reported when it goes past the whole cap.
//
// On admission the pool rows and the run's budget columns are written in
// tx; a refused run has nothing reserved.
func AdmitRun(tx *gorm.DB, run *model.FpRun, est RunEstimate) (Admission, error) {
	s := operation_setting.GetFingerprintSetting()
	caps := CurrentBudgetCaps(s)
	start := run.StartedAt
	if start == 0 {
		start = CurrentDeps().Now().Unix()
	}
	refused := Admission{DayStart: BudgetDayStart(start), Line: cmp.Or(run.BudgetLine, BudgetLineOf(run.Kind))}
	if refused.Line == "" {
		return Admission{}, fmt.Errorf("fingerprint: run %d of kind %s has no budget line", run.Id, run.Kind)
	}
	adm := refused
	drift := adm.Line == model.FpBudgetLineDrift
	refReserve := reservationOf(est.RefExpected, est.RefWorst, s.BudgetReserveFactor)

	var e2ePool, refPool *model.FpBudgetDay
	var err error
	if !drift {
		if e2ePool, err = model.LockFpBudgetDay(tx, adm.DayStart, model.FpBudgetPoolE2E); err != nil {
			return Admission{}, err
		}
	}
	adm.RefAdmitted = true
	if drift || !refReserve.IsZero() {
		if refPool, err = model.LockFpBudgetDay(tx, adm.DayStart, model.FpBudgetPoolReference); err != nil {
			return Admission{}, err
		}
		spent, reserved := Amount{refPool.SpentTokens, refPool.SpentUsd}, Amount{refPool.ReservedTokens, refPool.ReservedUsd}
		switch adm.Line {
		case model.FpBudgetLineConfirm:
		case model.FpBudgetLineDrift:
			// The review re-check is admitted like the confirm it holds, and
			// reported when it goes past the cap.
			adm.RefAdmitted = fits(spent, reserved, refReserve, caps.Reference, 1)
			if !adm.RefAdmitted && run.TriggerKind == model.FpTriggerReviewRecheck {
				adm.RefAdmitted, adm.RefOverdraft = true, overdraft(spent.Add(reserved).Add(refReserve), caps.Reference)
			}
		default:
			adm.RefAdmitted = fits(spent, reserved, refReserve.Add(est.RefAhead), caps.Reference, 1)
		}
	}

	if drift {
		adm.Admitted = adm.RefAdmitted
	} else {
		reserve := reservationOf(est.Expected, est.Worst, s.BudgetReserveFactor)
		if !adm.RefAdmitted {
			reserve = reservationOf(est.NoRefExpected, est.NoRefWorst, s.BudgetReserveFactor)
		}
		spent, reserved := Amount{e2ePool.SpentTokens, e2ePool.SpentUsd}, Amount{e2ePool.ReservedTokens, e2ePool.ReservedUsd}
		usable := 1 - min(max(s.ConfirmReserveShare, 0), 1)
		switch adm.Line {
		case model.FpBudgetLineChannelDiag:
			adm.Admitted = fits(spent, reserved, reserve.Add(est.Ahead), caps.E2E, usable)
		case model.FpBudgetLineConfirm:
			adm.Admitted = true
			if !fits(spent, reserved, reserve, caps.E2E, 1) {
				adm.Overdraft = overdraft(spent.Add(reserved).Add(reserve), caps.E2E)
			}
		default:
			adm.Admitted = fits(spent, reserved, reserve, caps.E2E, usable)
		}
		if !adm.Admitted {
			return refused, nil
		}
		e2ePool.ReservedTokens += reserve.Tokens
		e2ePool.ReservedUsd += reserve.USD
		if err := model.SaveFpBudgetDayTx(tx, e2ePool); err != nil {
			return Admission{}, err
		}
		adm.Reserved = reserve
	}
	if !adm.Admitted {
		return refused, nil
	}
	if refPool != nil && adm.RefAdmitted {
		refPool.ReservedTokens += refReserve.Tokens
		refPool.ReservedUsd += refReserve.USD
		if err := model.SaveFpBudgetDayTx(tx, refPool); err != nil {
			return Admission{}, err
		}
		adm.RefReserved = refReserve
	}

	err = model.UpdateFpRunTx(tx, run.Id, map[string]any{
		"budget_day":          adm.DayStart,
		"budget_line":         adm.Line,
		"reserved_tokens":     adm.Reserved.Tokens,
		"reserved_usd":        adm.Reserved.USD,
		"ref_reserved_tokens": adm.RefReserved.Tokens,
		"ref_reserved_usd":    adm.RefReserved.USD,
	})
	if err != nil {
		return Admission{}, err
	}
	run.BudgetDay, run.BudgetLine = adm.DayStart, adm.Line
	run.ReservedTokens, run.ReservedUsd = adm.Reserved.Tokens, adm.Reserved.USD
	run.RefReservedTokens, run.RefReservedUsd = adm.RefReserved.Tokens, adm.RefReserved.USD
	return adm, nil
}

// overdraft is how far total goes past cap in each capped unit.
func overdraft(total, cap Amount) Amount {
	var over Amount
	if cap.Tokens > 0 && total.Tokens > cap.Tokens {
		over.Tokens = total.Tokens - cap.Tokens
	}
	if cap.USD > 0 && total.USD > cap.USD {
		over.USD = total.USD - cap.USD
	}
	return over
}

// budgetOverText is how far a pool went over its cap, as the
// budget_confirm_overdraft notice states it: the USD rounded up to the
// cent ("US$0.42") when the USD cap was passed, else the tokens ("123456
// tokens").
func budgetOverText(over Amount) string {
	if over.USD > 0 {
		// The margin keeps a binary rounding error from adding a cent.
		return fmt.Sprintf("US$%.2f", math.Ceil(over.USD*100-1e-6)/100)
	}
	return strconv.FormatInt(over.Tokens, 10) + " tokens"
}

// NotifyBudgetOverdraft sends the budget_confirm_overdraft notice of an
// admission that went over the e2e cap, or the reference cap; call it after
// commit.
func NotifyBudgetOverdraft(adm Admission) error {
	day := BudgetDayName(adm.DayStart)
	var errs []error
	for _, o := range []struct {
		pool string
		over Amount
	}{{model.FpBudgetPoolE2E, adm.Overdraft}, {model.FpBudgetPoolReference, adm.RefOverdraft}} {
		if o.over.IsZero() {
			continue
		}
		_, err := NotifyRoot(NoticeBudgetConfirmOverdraft, "budget:"+o.pool+":"+day, map[string]any{
			"Pool": o.pool, "Day": day, "Over": budgetOverText(o.over),
		})
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// GuardRunRequest is the per-request budget guard (dr §16.4), in a
// transaction of its own before a request is sent: the run's actual spend on
// side plus worst, the request's worst case, must stay within the run's
// reservation on that side. Otherwise ExtendRunReservation grows it under
// the admission rules by a quarter of the reservation the run was admitted
// with (its start record's AuditRecord.Budget; nothing for a run without
// one), or by the shortfall when that is more. It reports false when the
// extension is refused: an e2e audit or a channel diagnosis then stops with
// budget_exhausted. A confirm is always extended.
func GuardRunRequest(tx *gorm.DB, runID int64, side string, worst Amount) (bool, error) {
	run, err := lockFpRunBudget(tx, runID)
	if err != nil {
		return false, err
	}
	actual, reserved, err := runSide(run, side)
	if err != nil {
		return false, err
	}
	need := actual.Add(worst)
	if need.Tokens <= reserved.Tokens && need.USD <= reserved.USD+1e-9 {
		return true, nil
	}
	stored, err := model.GetFpRunTx(tx, runID)
	if err != nil {
		return false, err
	}
	var record AuditRecord
	if stored.LayerResults != "" {
		if err := common.UnmarshalJsonStr(string(stored.LayerResults), &record); err != nil {
			return false, fmt.Errorf("fingerprint: decode the record of run %d: %w", runID, err)
		}
	}
	var admitted Amount
	if record.Budget != nil {
		admitted = record.Budget.Reserved
		if side == BudgetSideReference {
			admitted = record.Budget.RefReserved
		}
	}
	chunk := scaleAmount(admitted, budgetExtendShare)
	short := Amount{Tokens: max(need.Tokens-reserved.Tokens, 0), USD: max(need.USD-reserved.USD, 0)}
	chunk = Amount{Tokens: max(chunk.Tokens, short.Tokens), USD: max(chunk.USD, short.USD)}
	return extendRunReservation(tx, run, side, chunk)
}

// GuardFillerRequest is the budget guard of a filler, in the transaction
// that claims it: the run's actual spend on the audited side plus worst
// must fit the run's current reservation. It never extends the
// reservation, so a filler can neither take budget from the probes nor
// stop the run; a refused filler is skipped.
func GuardFillerRequest(tx *gorm.DB, runID int64, worst Amount) (bool, error) {
	run, err := lockFpRunBudget(tx, runID)
	if err != nil {
		return false, err
	}
	actual, reserved, err := runSide(run, BudgetSideAudited)
	if err != nil {
		return false, err
	}
	need := actual.Add(worst)
	return need.Tokens <= reserved.Tokens && need.USD <= reserved.USD+1e-9, nil
}

// ExtendRunReservation grows the run's reservation on side by chunk under
// the admission rules of its line, locking the run row before the pool row
// (dr §2.3). It reports whether the extension was granted.
func ExtendRunReservation(tx *gorm.DB, runID int64, side string, chunk Amount) (bool, error) {
	run, err := lockFpRunBudget(tx, runID)
	if err != nil {
		return false, err
	}
	return extendRunReservation(tx, run, side, chunk)
}

func extendRunReservation(tx *gorm.DB, run *model.FpRun, side string, chunk Amount) (bool, error) {
	s := operation_setting.GetFingerprintSetting()
	caps := CurrentBudgetCaps(s)
	poolName, cap, scale := model.FpBudgetPoolE2E, caps.E2E, 1-min(max(s.ConfirmReserveShare, 0), 1)
	if side == BudgetSideReference {
		poolName, cap, scale = model.FpBudgetPoolReference, caps.Reference, 1
	}
	day := run.BudgetDay
	if day == 0 {
		day = BudgetDayStart(run.StartedAt)
	}
	pool, err := model.LockFpBudgetDay(tx, day, poolName)
	if err != nil {
		return false, err
	}
	spent, reserved := Amount{pool.SpentTokens, pool.SpentUsd}, Amount{pool.ReservedTokens, pool.ReservedUsd}
	always := run.BudgetLine == model.FpBudgetLineConfirm ||
		run.BudgetLine == model.FpBudgetLineDrift && run.TriggerKind == model.FpTriggerReviewRecheck
	if !always && !fits(spent, reserved, chunk, cap, scale) {
		return false, nil
	}
	pool.ReservedTokens += chunk.Tokens
	pool.ReservedUsd += chunk.USD
	if err := model.SaveFpBudgetDayTx(tx, pool); err != nil {
		return false, err
	}
	fields := map[string]any{"reserved_tokens": run.ReservedTokens + chunk.Tokens, "reserved_usd": run.ReservedUsd + chunk.USD}
	if side == BudgetSideReference {
		fields = map[string]any{"ref_reserved_tokens": run.RefReservedTokens + chunk.Tokens, "ref_reserved_usd": run.RefReservedUsd + chunk.USD}
	}
	return true, model.UpdateFpRunTx(tx, run.Id, fields)
}

// lockFpRunBudget reads the budget columns of a run locked until tx ends.
func lockFpRunBudget(tx *gorm.DB, runID int64) (*model.FpRun, error) {
	run, err := model.LockFpRunBudget(tx, runID)
	if err != nil {
		return nil, fmt.Errorf("fingerprint: lock run %d: %w", runID, err)
	}
	return run, nil
}

// runSide is the actual spend and the reservation of the run on side.
func runSide(run *model.FpRun, side string) (actual, reserved Amount, err error) {
	switch side {
	case BudgetSideAudited:
		return Amount{run.TokensUsed, run.CostEstimate}, Amount{run.ReservedTokens, run.ReservedUsd}, nil
	case BudgetSideReference:
		return Amount{run.RefTokensUsed, run.RefCostUsd}, Amount{run.RefReservedTokens, run.RefReservedUsd}, nil
	}
	return Amount{}, Amount{}, errBudgetUnknownSide
}

// budgetLineTotal is one line of FpBudgetDay.LineTotals.
type budgetLineTotal struct {
	Tokens   int64   `json:"tokens"`
	USD      float64 `json:"usd"`
	Requests int64   `json:"requests"`
}

// PoolCharge is what a run costs its budget pool: its spend in both units
// and its request rows, of which EstimatedRequests were charged at an
// estimate.
type PoolCharge struct {
	Amount
	Requests          int64 `json:"requests"`
	EstimatedRequests int64 `json:"estimated_requests"`
}

// registrationCharge is all that a run of the registration pool
// (registration, LINEUP pool, framing) has cost so far: its spend on both
// sides and every request row it sent (counts).
func registrationCharge(run *model.FpRun, counts model.FpRunRequestCharges) PoolCharge {
	return PoolCharge{Amount: Amount{run.TokensUsed + run.RefTokensUsed, run.CostEstimate + run.RefCostUsd},
		Requests: counts.Audited + counts.Reference, EstimatedRequests: counts.AuditedEstimated + counts.ReferenceEstimated}
}

// SettleRun books a finished run into the ledger (dr §16.5), inside the
// finalize transaction that holds the run row: it releases the run's
// reservations, adds its actual spend, requests and estimated requests to
// the pool rows of its budget day (e2e, then reference; registration and
// LINEUP-pool runs into registration) and to its line's totals, and sets
// settled_at. A settled run is left alone, so a retried finalize or the
// maintenance task can call it again. A run of the registration pool is
// settled only once it ended, and for what it cost beyond the settled
// charge its progress records: a resume of a settled registration or
// LINEUP-pool run reopens its settlement (registrationRun.markRunning), so
// the spend after the resume is booked when the run ends again.
func SettleRun(tx *gorm.DB, runID int64, now int64) (bool, error) {
	run, err := lockFpRunBudget(tx, runID)
	if err != nil {
		return false, err
	}
	if run.SettledAt > 0 {
		return false, nil
	}
	counts, err := model.CountFpRunRequestCharges(tx, run.Id)
	if err != nil {
		return false, err
	}
	day := run.BudgetDay
	if day == 0 {
		day = BudgetDayStart(cmp.Or(run.StartedAt, run.CreatedAt))
	}
	line := cmp.Or(run.BudgetLine, BudgetLineOf(run.Kind))
	type part struct {
		pool             string
		reserved, actual Amount
		requests, est    int64
		// filler is the part of actual and requests booked on the filler
		// line instead of the run's line.
		filler         Amount
		fillerRequests int64
	}
	var parts []part
	switch run.Kind {
	case model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel, model.FpRunKindDrift:
		if run.Kind != model.FpRunKindDrift {
			parts = append(parts, part{pool: model.FpBudgetPoolE2E, reserved: Amount{run.ReservedTokens, run.ReservedUsd},
				actual: Amount{run.TokensUsed, run.CostEstimate}, requests: counts.Audited, est: counts.AuditedEstimated,
				filler: Amount{counts.FillerTokens, counts.FillerUSD}, fillerRequests: counts.Filler})
		}
		parts = append(parts, part{pool: model.FpBudgetPoolReference, reserved: Amount{run.RefReservedTokens, run.RefReservedUsd},
			actual: Amount{run.RefTokensUsed, run.RefCostUsd}, requests: counts.Reference, est: counts.ReferenceEstimated})
	default:
		if !finished(run) {
			// A resumed run that a settlement read as ended before the
			// resume committed.
			return false, nil
		}
		if line == "" {
			line = run.Kind
		}
		var progress struct {
			Settled PoolCharge `json:"settled"`
		}
		if run.Progress != "" {
			if err := common.UnmarshalJsonStr(run.Progress, &progress); err != nil {
				return false, fmt.Errorf("fingerprint: decode the progress of run %d: %w", run.Id, err)
			}
		}
		charge, booked := registrationCharge(run, counts), progress.Settled
		parts = append(parts, part{pool: model.FpBudgetPoolRegistration, reserved: Amount{run.ReservedTokens, run.ReservedUsd},
			actual: Amount{charge.Tokens - booked.Tokens, charge.USD - booked.USD}, requests: charge.Requests - booked.Requests,
			est: charge.EstimatedRequests - booked.EstimatedRequests})
	}
	for _, p := range parts {
		if p.reserved.IsZero() && p.actual.IsZero() && p.requests == 0 {
			continue
		}
		pool, err := model.LockFpBudgetDay(tx, day, p.pool)
		if err != nil {
			return false, err
		}
		pool.ReservedTokens = max(pool.ReservedTokens-p.reserved.Tokens, 0)
		pool.ReservedUsd = max(pool.ReservedUsd-p.reserved.USD, 0)
		pool.SpentTokens += p.actual.Tokens
		pool.SpentUsd += p.actual.USD
		pool.Requests += p.requests
		pool.EstimatedRequests += p.est
		totals := map[string]budgetLineTotal{}
		if pool.LineTotals != "" {
			if err := common.UnmarshalJsonStr(pool.LineTotals, &totals); err != nil {
				return false, fmt.Errorf("fingerprint: decode the line totals of budget day %d pool %s: %w", day, p.pool, err)
			}
		}
		// The run's own line gets its spend without the fillers, which the
		// filler line gets; the pool keeps the whole spend.
		total := totals[line]
		total.Tokens += p.actual.Tokens - p.filler.Tokens
		total.USD += p.actual.USD - p.filler.USD
		total.Requests += p.requests - p.fillerRequests
		totals[line] = total
		if p.fillerRequests > 0 || !p.filler.IsZero() {
			filler := totals[model.FpBudgetLineFiller]
			filler.Tokens += p.filler.Tokens
			filler.USD += p.filler.USD
			filler.Requests += p.fillerRequests
			totals[model.FpBudgetLineFiller] = filler
		}
		text, err := common.Marshal(totals)
		if err != nil {
			return false, err
		}
		pool.LineTotals = string(text)
		if err := model.SaveFpBudgetDayTx(tx, pool); err != nil {
			return false, err
		}
	}
	return true, model.UpdateFpRunTx(tx, run.Id, map[string]any{"settled_at": now, "budget_day": day, "budget_line": line})
}
