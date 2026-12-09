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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// Audits every N days: an audit target whose N (audit_interval_days, its
// own or the setting's) is 2 or more gets one scheduled audit per window of
// N UTC days, under a method version with an interval rule. The windows and
// the day of each window's audit are drawn from the data key, so they are
// the same on every node and tick and no outsider can compute them. N = 1
// is the daily plan of audits_per_day, unchanged. Nothing here is stored:
// the plan reads the window's runs.

const (
	// auditIntervalKeyLabel is the DataSubkey label of the window grid.
	auditIntervalKeyLabel = "fp-audit-interval-v1"
	// Labels of the keyed day of a window: the scheduled audit's and the
	// daily channel diagnosis's.
	windowLabelAudit     = "day"
	windowLabelDiagnosis = "diag"
	// auditIntervalMaxDays bounds N, as the setting audit_interval_days is
	// bounded.
	auditIntervalMaxDays = 30
)

// windowMissedReasons are the cancel reasons of the scheduled runs of a
// window that ended without an audit for which audit_window_missed is
// sent: losses to the budget, a confirm or downtime. A window lost to a
// gate with a notice of its own (no_baseline, baseline_stale,
// method_incompatible, bank_low, …) gets none.
var windowMissedReasons = []string{AuditGateBudget, AuditGateMissedSchedule, AuditGateDeferredPastDay, AuditStopInternalError}

// AuditWindow is the window of Days UTC days of one audit target that holds
// a day, and the keyed day of the window. With K = DataSubkey(
// "fp-audit-interval-v1"), H(x) the first 8 bytes of HMAC-SHA256(K, x) as a
// big-endian unsigned integer, N the target's interval and d the day's
// number (Unix seconds / 86400):
//   - the phase is φ = H("phase|<target id>|<N>") mod N;
//   - the window index is w = ⌊(d + φ) / N⌋, its first day w·N − φ, and the
//     day's index in it i = (d + φ) mod N;
//   - the keyed day is c = H("<label>|<target id>|<N>|<w>") mod N, label
//     "day" for the scheduled audit and "diag" for the daily channel
//     diagnosis.
//
// Ids and numbers are written in decimal. One keyed draw per window is
// exactly uniform on its days, as drawing each day with probability one
// over the days left would be, and it does not compound over ticks.
type AuditWindow struct {
	Days  int
	Index int64
	// Start is the first second of the window's first day.
	Start int64
	// Day is the index i of the day the window was asked for, Keyed the
	// keyed day c.
	Day   int
	Keyed int
}

// End is the first second after the window.
func (w AuditWindow) End() int64 { return w.Start + int64(w.Days)*budgetDaySeconds }

// auditWindowOf is the window of n days (n ≥ 2) of the target that holds the
// UTC day starting at dayStart (not before 1970), with the keyed day of
// label, under the window key.
func auditWindowOf(key []byte, targetID int64, n int, dayStart int64, label string) AuditWindow {
	days := int64(n)
	phase := int64(keyedDraw(key, fmt.Sprintf("phase|%d|%d", targetID, n)) % uint64(n))
	shifted := dayStart/budgetDaySeconds + phase
	w := AuditWindow{Days: n, Index: shifted / days, Day: int(shifted % days)}
	w.Start = (w.Index*days - phase) * budgetDaySeconds
	w.Keyed = int(keyedDraw(key, fmt.Sprintf("%s|%d|%d|%d", label, targetID, n, w.Index)) % uint64(n))
	return w
}

// keyedDraw is H(x) of AuditWindow: the first 8 bytes of HMAC-SHA256(key,
// x), big-endian. Taken mod N ≤ 30 its bias is below 2⁻⁵⁹.
func keyedDraw(key []byte, x string) uint64 {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(x))
	return binary.BigEndian.Uint64(mac.Sum(nil)[:8])
}

// auditIntervalDays is the N of a target under def: its audit_interval_days
// when it is 1 to 30, else the setting's; 1 when def has no interval rule
// (the overview then warns interval_needs_method).
func auditIntervalDays(def MethodDefinition, s *operation_setting.FingerprintSetting, target *model.FpAuditTarget) int {
	if def.Suite.Audit == nil || def.Suite.Audit.Interval == nil {
		return 1
	}
	if target != nil && target.AuditIntervalDays >= 1 && target.AuditIntervalDays <= auditIntervalMaxDays {
		return target.AuditIntervalDays
	}
	return min(max(s.AuditIntervalDays, 1), auditIntervalMaxDays)
}

// auditRate is how many scheduled audits a day a target gets under def on
// average: its audits_per_day (or audits_per_model_per_day) when its N is 1,
// else 1/N.
func auditRate(def MethodDefinition, s *operation_setting.FingerprintSetting, target *model.FpAuditTarget) float64 {
	if n := auditIntervalDays(def, s, target); n >= 2 {
		return 1 / float64(n)
	}
	if target != nil && target.AuditsPerDay > 0 {
		return float64(target.AuditsPerDay)
	}
	return float64(max(s.AuditsPerModelPerDay, 1))
}

// stateWindowDays is the look-back window W, in days, of a model's state:
// under a method with an interval rule max(StateWindowMinDays, PerInterval
// × N + SlackDays) for the model's N (7 at N = 1 under the default rule),
// else 7 (spec §4.2).
func stateWindowDays(def MethodDefinition, s *operation_setting.FingerprintSetting, target *model.FpAuditTarget) int {
	if def.Suite.Audit == nil || def.Suite.Audit.Interval == nil {
		return judge.ConsistentWindowDays
	}
	rule := def.Suite.Audit.Interval
	return max(rule.StateWindowMinDays, rule.PerInterval*auditIntervalDays(def, s, target)+rule.SlackDays)
}

// auditWindowMissed reports whether the window before w ended without a
// scheduled audit for a reason audit_window_missed reports: the target
// existed unchanged since before that window began (it is enabled now),
// the window has no run that spent or may spend, and every scheduled run
// it had was cancelled for one of windowMissedReasons (or it had none).
func auditWindowMissed(target model.FpAuditTarget, w AuditWindow) (bool, error) {
	start := w.Start - int64(w.Days)*budgetDaySeconds
	if target.CreatedAt > start || target.UpdatedAt > start {
		return false, nil
	}
	spending, err := model.CountFpSpendingScheduledRunsTx(model.DB, target.Id, start, w.Start)
	if err != nil || spending > 0 {
		return false, err
	}
	reasons, err := model.ListFpScheduledRunReasonsTx(model.DB, target.Id, start, w.Start)
	if err != nil {
		return false, err
	}
	for _, reason := range reasons {
		if !slices.Contains(windowMissedReasons, reason) {
			return false, nil
		}
	}
	return true, nil
}
