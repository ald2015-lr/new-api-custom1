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

import "github.com/QuantumNous/new-api/service/fingerprint/judge"

// AuditRecordVersionV1 is the version of the AuditRecord layout.
const AuditRecordVersionV1 = "audit-record-v1"

// AuditRecord is what an end-to-end audit run measured and decided, stored
// in fp_runs.layer_results. BuildAuditBody publishes it in the run's audit
// entry. It never holds probe or answer texts: LINEUP keeps reply hashes,
// Notes and Skipped hold codes, and ClientProfile stays admin-only.
type AuditRecord struct {
	Version       string            `json:"version"`
	Seed          string            `json:"seed"`
	PlanHash      string            `json:"plan_hash"`
	WindowStart   int64             `json:"window_start"`
	WindowEnd     int64             `json:"window_end"`
	Protocol      Protocol          `json:"protocol"`
	ClientProfile string            `json:"client_profile"`
	Modes         AuditModes        `json:"modes"`
	Requests      AuditRequestStats `json:"requests"`
	L1            *AuditL1          `json:"l1,omitempty"`
	KBF           *AuditKBF         `json:"kbf,omitempty"`
	FC            *AuditFC          `json:"fc,omitempty"`
	Lineup        *AuditLineup      `json:"lineup,omitempty"`
	L0            *AuditL0          `json:"l0,omitempty"`
	L3            AuditL3           `json:"l3"`
	Decision      judge.Decision    `json:"decision"`
	// Stop is the reason a stopped run stopped; "" for a run that finished
	// normally.
	Stop    string            `json:"stop,omitempty"`
	Skipped map[string]string `json:"skipped,omitempty"` // layer -> reason code
	Notes   []string          `json:"notes,omitempty"`
	// Budget is what the run's admission reserved at its start (dr §16.3).
	// Admin-only: the audit entry does not carry it.
	Budget *AuditBudget `json:"budget,omitempty"`
	// Drift is what a drift check measured besides its KBF and FC layers
	// (dr §13.2); nil for every other run.
	Drift *AuditDrift `json:"drift,omitempty"`
}

// AuditDrift is the L1 recount and the KBF self-agreement of a drift
// check.
type AuditDrift struct {
	L1  *AuditDriftL1 `json:"l1,omitempty"`
	KBF *DriftKBF     `json:"kbf,omitempty"`
}

// AuditDriftL1 is the L1 recount of a drift check: the valid recounts by
// string, and the strings whose recount differs from the baseline's vector
// (hard evidence l1_changed).
type AuditDriftL1 struct {
	Planned int            `json:"planned"`
	Valid   int            `json:"valid"`
	Recount map[string]int `json:"recount"`
	Changed []string       `json:"changed"`
}

// AuditBudget are the reservations a run's admission took on each side.
// The per-request guard grows a reservation in chunks of a quarter of
// these (dr §16.4), so a finalize that rewrites the record keeps them.
type AuditBudget struct {
	Reserved    Amount `json:"reserved"`
	RefReserved Amount `json:"ref_reserved"`
}

// AuditModes are the method's evidence modes of the run (AuditSuite); they
// are the role of each layer in the audit entry.
type AuditModes struct {
	L1     string `json:"l1"`     // flag_only | hard
	Lineup string `json:"lineup"` // advisory | scored
	L0     string `json:"l0"`     // flag_only | hard
}

// AuditRequestStats counts the run's requests.
type AuditRequestStats struct {
	Planned  int `json:"planned"`
	Sent     int `json:"sent"`
	Answered int `json:"answered"`
	Invalid  int `json:"invalid"`
	Failed   int `json:"failed"`
	Skipped  int `json:"skipped"`
	Fillers  int `json:"fillers"`
	// FillersSent are the filler rows that were sent (answered, or failed
	// after their send), set by the finalize of a run whose method has a
	// filler rule; the audit entry publishes it as fillers.
	FillersSent    *int           `json:"fillers_sent,omitempty"`
	Children       int            `json:"children"`
	FailureClasses map[string]int `json:"failure_classes,omitempty"`
	InvalidReasons map[string]int `json:"invalid_reasons,omitempty"`
}

// AuditL1 is the L1 layer: the vector of each round and the judgment.
type AuditL1 struct {
	Mode    string           `json:"mode"`
	Rounds  []judge.L1Vector `json:"rounds"`
	Result  judge.L1Result   `json:"result"`
	Retries int              `json:"retries"`
}

// AuditKBF is the KBF layer and the agreement of its second round.
type AuditKBF struct {
	BatchID        string          `json:"batch_id"`
	Result         judge.KBFResult `json:"result"`
	Round2Valid    int             `json:"round2_valid"`
	Round2Disagree int             `json:"round2_disagree"`
}

// AuditFC is the FC layer and the valid answers per question.
type AuditFC struct {
	BatchID  string         `json:"batch_id"`
	Result   judge.FCResult `json:"result"`
	Answered map[string]int `json:"answered"`
}

// AuditLineup is the LINEUP layer: its evidence mode, its turns and the
// combined result.
type AuditLineup struct {
	BatchID  string             `json:"batch_id"`
	Evidence string             `json:"evidence"`
	Turns    []AuditLineupTurn  `json:"turns"`
	Result   judge.LineupResult `json:"result"`
}

// AuditLineupTurn is one LINEUP turn: the five candidates' scores, the rank
// variable u and the hashes of the five replies (never their texts).
type AuditLineupTurn struct {
	Seq         int       `json:"seq"`
	SessionID   string    `json:"session_id"`
	Turn        int       `json:"turn"`
	Valid       bool      `json:"valid"`
	Reason      string    `json:"reason,omitempty"`
	Scores      []float64 `json:"scores"`
	U           float64   `json:"u"`
	ReplySHA256 []string  `json:"reply_sha256"`
	RefSpreadS  float64   `json:"ref_spread_s"`
}

// AuditL0 is the L0 signature check of the run against the baseline's.
type AuditL0 struct {
	Check   BaselineL0 `json:"check"`
	Verdict string     `json:"verdict"`
	Reason  string     `json:"reason"`
	Mode    string     `json:"mode"`
}

// AuditL3 counts the protocol observations behind the purity flags.
type AuditL3 struct {
	Eligible   int `json:"eligible"`
	Mismatched int `json:"mismatched"`
	FramingOK  int `json:"framing_ok"`
}
