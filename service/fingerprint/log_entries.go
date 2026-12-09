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
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"

	"gorm.io/gorm"
)

// LogEntryType is the type of a transparency log entry.
type LogEntryType string

const (
	LogEntryKeys        LogEntryType = "keys"
	LogEntryMethod      LogEntryType = "method"
	LogEntryBaseline    LogEntryType = "baseline"
	LogEntryBatchCommit LogEntryType = "batch_commit"
	LogEntryBatchReveal LogEntryType = "batch_reveal"
	LogEntryAudit       LogEntryType = "audit"
	LogEntryStateChange LogEntryType = "state_change"
	LogEntryIncident    LogEntryType = "incident"
	LogEntryDrift       LogEntryType = "drift"
	LogEntryEval        LogEntryType = "eval"
	LogEntryAnchor      LogEntryType = "anchor"
	LogEntryAnnotation  LogEntryType = "annotation"
	// Reserved for phase 5; nothing appends them yet.
	LogEntryExternalSubmission LogEntryType = "external_submission"
	LogEntrySentinelReveal     LogEntryType = "sentinel_reveal"
)

// appendableLogEntryTypes are the types AppendLogEntryTx accepts.
var appendableLogEntryTypes = []LogEntryType{
	LogEntryKeys, LogEntryMethod, LogEntryBaseline, LogEntryBatchCommit, LogEntryBatchReveal, LogEntryAudit,
	LogEntryStateChange, LogEntryIncident, LogEntryDrift, LogEntryEval, LogEntryAnchor, LogEntryAnnotation,
}

// LogEnvelope is what an entry's canonical JSON encodes. Its leaf hash is
// SHA-256(0x00 || canonical JSON). Hashes in bodies are lower-case hex,
// times unix seconds, 64-bit seeds hex strings, and nothing secret (channel
// ids, names or hosts, group names, keys, unrevealed probe text) appears.
type LogEnvelope struct {
	Schema string       `json:"schema"`
	Type   LogEntryType `json:"type"`
	Time   int64        `json:"time"`
	Body   any          `json:"body"`
}

// Changes recorded by a keys entry, and the reasons of a log key addition.
const (
	LogKeysGenesis      = "genesis"
	LogKeysAddLogKey    = "add_log_key"
	LogKeysRetireLogKey = "retire_log_key"
	LogKeysSetAnchorKey = "set_anchor_key"

	LogKeyReasonScheduled  = "scheduled"
	LogKeyReasonCompromise = "compromise"
)

// LogLabelScheme is how channel labels are made (ChannelLabel).
const LogLabelScheme = "hmac-sha256/v1:fp-channel-label/v1:8hex"

// AnchorKeyAlgorithm is the signature algorithm of anchor keys.
const AnchorKeyAlgorithm = "ecdsa-p256-sha256"

// LogKeysBody is a keys entry: the genesis entry (index 0) and every key
// change.
type LogKeysBody struct {
	Origin string `json:"origin"`
	// LogVerifierKeys are the sumdb/note verifier keys whose signatures
	// count on checkpoints of every tree size above this entry's index,
	// until the next keys entry: one key, two during a rotation.
	LogVerifierKeys []string    `json:"log_verifier_keys"`
	AnchorKeys      []AnchorKey `json:"anchor_keys"`
	Change          string      `json:"change"`
	Reason          string      `json:"reason,omitempty"`
	// LabelScheme and LabelKeyCommitment are fixed at genesis and omitted
	// in later entries.
	LabelScheme        string       `json:"label_scheme,omitempty"`
	LabelKeyCommitment string       `json:"label_key_commitment,omitempty"`
	Rekor              *RekorTarget `json:"rekor,omitempty"`
	OTSCalendars       []string     `json:"ots_calendars,omitempty"`
}

// AnchorKey is a public key allowed to sign Rekor anchors.
type AnchorKey struct {
	Algorithm    string `json:"algorithm"`
	PublicKeyDER string `json:"public_key_der"` // std base64 PKIX DER
	KeyID        string `json:"key_id"`         // hex SHA-256(PKIX DER)
}

// RekorTarget is the Rekor instance that anchors the log.
type RekorTarget struct {
	URL   string `json:"url"`
	LogID string `json:"log_id"`
}

// MethodBody is a method entry: the pre-registered method version.
// SuiteHash is the hex SHA-256 of the canonical Definition.
type MethodBody struct {
	Version           string          `json:"version"`
	SuiteHash         string          `json:"suite_hash"`
	Definition        json.RawMessage `json:"definition"`
	ActivatedAt       int64           `json:"activated_at"`
	SupersedesVersion string          `json:"supersedes_version,omitempty"`
}

// BaselineBody is a baseline entry. FC reference counts are left out: they
// would reveal answers to questions that are still secret, and are
// published per batch at reveal.
type BaselineBody struct {
	BaselineID     int64           `json:"baseline_id"`
	Model          string          `json:"model"`
	SourceType     string          `json:"source_type"`
	Vendor         string          `json:"vendor"`
	Protocol       string          `json:"protocol"`
	MethodVersion  string          `json:"method_version"`
	MethodLogIndex int64           `json:"method_log_index"`
	CapturedAt     int64           `json:"captured_at"`
	Profile        json.RawMessage `json:"profile"`
	// DataSHA256 is the hex SHA-256 of the canonical baseline data.
	DataSHA256  string             `json:"data_sha256"`
	L1          map[string]int     `json:"l1,omitempty"`
	KBF         *BaselineKBFPublic `json:"kbf,omitempty"`
	FC          *BaselineFCPublic  `json:"fc,omitempty"`
	Calibration CalibrationPublic  `json:"calibration"`
	// SupersedesLogIndex is the entry of the baseline this one replaced,
	// -1 when none was logged.
	SupersedesLogIndex int64 `json:"supersedes_log_index"`
	// Revision is the rule of a derived baseline (data.derivation.rule).
	Revision string `json:"revision,omitempty"`
}

// BaselineKBFPublic is the public part of a baseline's KBF calibration.
type BaselineKBFPublic struct {
	P0              float64 `json:"p0"`
	KSelf           int     `json:"k_self"`
	NSelf           int     `json:"n_self"`
	R0              float64 `json:"r0"`
	ItemsPerRequest int     `json:"items_per_request"`
	BatchSize       int     `json:"batch_size"`
}

// BaselineFCPublic is the public part of a baseline's FC fingerprint.
// EmptyRule is how empty answers count: "invalid", or "other" (the rule of
// baselines that state none).
type BaselineFCPublic struct {
	Questions int      `json:"questions"`
	Batches   []string `json:"batches"`
	EmptyRule string   `json:"empty_rule"`
}

// CalibrationPublic summarizes a baseline's calibration report.
type CalibrationPublic struct {
	HonestRuns       int                `json:"honest_runs"`
	HonestFPR        float64            `json:"honest_fpr"`
	HonestFPRUpper95 float64            `json:"honest_fpr_upper95"`
	PassRate         float64            `json:"pass_rate"`
	Activatable      bool               `json:"activatable"`
	Distinguish      map[string]float64 `json:"distinguish"`
	// Acceptance is the calibration acceptance gate of activation, absent
	// for a calibration made without it.
	Acceptance *CalibrationAcceptancePublic `json:"acceptance,omitempty"`
}

// CalibrationAcceptancePublic is the calibration acceptance gate of a
// baseline's activation (CalibrationGate): the honest false-positive rate
// limit and whether the rate and its upper 95% bound kept within it, the
// honest INCONCLUSIVE share and its limit, and whether the baseline was
// accepted.
type CalibrationAcceptancePublic struct {
	MaxFPR           float64 `json:"max_fpr"`
	HonestFPROK      bool    `json:"honest_fpr_ok"`
	Upper95OK        bool    `json:"upper95_ok"`
	InconclusiveRate float64 `json:"inconclusive_rate"`
	MaxInconclusive  float64 `json:"max_inconclusive"`
	InconclusiveOK   bool    `json:"inconclusive_ok"`
	Accepted         bool    `json:"accepted"`
}

// BatchCommitBody is a batch_commit entry. BaselineID is the listing
// baseline; Leaf and Tree are the method's own wording.
type BatchCommitBody struct {
	BatchID          string `json:"batch_id"`
	Layer            string `json:"layer"`
	Model            string `json:"model"`
	BaselineID       int64  `json:"baseline_id"`
	BaselineLogIndex int64  `json:"baseline_log_index"`
	MethodVersion    string `json:"method_version"`
	ItemCount        int    `json:"item_count"`
	MerkleRoot       string `json:"merkle_root"`
	Leaf             string `json:"leaf"`
	Tree             string `json:"tree"`
	MaxUses          int    `json:"max_uses"`
	MaxDays          int    `json:"max_days"`
	RevealDelayDays  int    `json:"reveal_delay_days"`
}

// BatchRevealBody is a batch_reveal entry: the plaintext BatchContent and,
// for FC, the reference counts of the listing baseline.
type BatchRevealBody struct {
	BatchID        string          `json:"batch_id"`
	CommitLogIndex int64           `json:"commit_log_index"`
	MerkleRoot     string          `json:"merkle_root"`
	ActivatedAt    int64           `json:"activated_at"`
	RetiredAt      int64           `json:"retired_at"`
	Uses           int             `json:"uses"`
	Content        json.RawMessage `json:"content"`
	Reference      json.RawMessage `json:"reference,omitempty"`
}

// AuditBody is an audit entry: one end-to-end, confirm or channel run.
type AuditBody struct {
	RunID             int64           `json:"run_id"`
	Kind              string          `json:"kind"`
	Path              string          `json:"path"`
	TriggerKind       string          `json:"trigger_kind"`
	Model             string          `json:"model"`
	RunnerID          string          `json:"runner_id"`
	NetworkPolicy     string          `json:"network_policy"`
	ChannelLabel      string          `json:"channel_label,omitempty"`
	MethodVersion     string          `json:"method_version"`
	MethodLogIndex    int64           `json:"method_log_index"`
	BaselineLogIndex  int64           `json:"baseline_log_index"`
	BaselineSource    string          `json:"baseline_source"`
	Batches           []AuditBatchRef `json:"batches"`
	ConfirmOfLogIndex int64           `json:"confirm_of_log_index"`
	Seed              string          `json:"seed"`
	PlanHash          string          `json:"plan_hash"`
	WindowStart       int64           `json:"window_start"`
	WindowEnd         int64           `json:"window_end"`
	StartedAt         int64           `json:"started_at"`
	FinishedAt        int64           `json:"finished_at"`
	ProbesSent        int             `json:"probes_sent"`
	// Fillers are the filler requests the run sent; absent for a run whose
	// method has no filler rule, so the entries of those runs keep their
	// bytes.
	Fillers        *int          `json:"fillers,omitempty"`
	Result         string        `json:"result"`
	DecisionReason string        `json:"decision_reason"`
	AbortReason    string        `json:"abort_reason,omitempty"`
	PAudit         *float64      `json:"p_audit"`
	Layers         []AuditLayer  `json:"layers"`
	HardEvidence   []string      `json:"hard_evidence"`
	PurityFlags    []PurityFlag  `json:"purity_flags"`
	Mix            *MixPublic    `json:"mix,omitempty"`
	Attribution    *string       `json:"attribution,omitempty"`
	Results        ResultsDigest `json:"results"`
}

// AuditBatchRef is an item-bearing batch an audit used, with its commit.
type AuditBatchRef struct {
	BatchID        string `json:"batch_id"`
	Layer          string `json:"layer"`
	CommitLogIndex int64  `json:"commit_log_index"`
}

// AuditLayer is one layer of an audit or drift entry. Role is the method's
// mode of the layer; P is null for l1 and l0 and for an invalid layer.
type AuditLayer struct {
	Layer  string          `json:"layer"`
	Role   string          `json:"role"`
	P      *float64        `json:"p"`
	Valid  bool            `json:"valid"`
	N      int             `json:"n"`
	Detail json.RawMessage `json:"detail"`
}

// PurityFlag is a public purity flag; Value is null, a number or a string.
type PurityFlag struct {
	Flag  string `json:"flag"`
	Value any    `json:"value"`
}

// MixPublic is a run's substitution-rate estimate: {eps, lo, hi, g1_source},
// or the envelope form {eps_min, eps_max, lo, hi} when no model was
// attributed.
type MixPublic struct {
	Eps      *float64 `json:"eps,omitempty"`
	EpsMin   *float64 `json:"eps_min,omitempty"`
	EpsMax   *float64 `json:"eps_max,omitempty"`
	Lo       float64  `json:"lo"`
	Hi       float64  `json:"hi"`
	G1Source string   `json:"g1_source,omitempty"`
}

// ResultsDigest commits an audit entry to all its probe results
// (ProbeResultsRoot).
type ResultsDigest struct {
	Count  int    `json:"count"`
	Root   string `json:"root"`
	Scheme string `json:"scheme"`
}

// StateChangeBody is a state_change entry.
type StateChangeBody struct {
	Model            string   `json:"model"`
	Path             string   `json:"path"`
	From             string   `json:"from"`
	To               string   `json:"to"`
	Reason           string   `json:"reason"`
	PurityFlags      []string `json:"purity_flags"`
	At               int64    `json:"at"`
	AuditLogIndexes  []int64  `json:"audit_log_indexes"`
	BaselineLogIndex int64    `json:"baseline_log_index"`
	IncidentID       int64    `json:"incident_id,omitempty"`
	// WindowDays is the look-back window of the state in days, written
	// only when it is not the 7 days of a model audited daily (a model
	// audited every N days), so a daily model's entries keep their bytes.
	WindowDays int `json:"window_days,omitempty"`
}

// IncidentBody is an incident entry; Note is admin text that passed
// ValidatePublicNote.
type IncidentBody struct {
	IncidentID        int64   `json:"incident_id"`
	Model             string  `json:"model"`
	Event             string  `json:"event"`
	At                int64   `json:"at"`
	TriggerLogIndexes []int64 `json:"trigger_log_indexes,omitempty"`
	Action            string  `json:"action,omitempty"`
	ChannelLabel      string  `json:"channel_label,omitempty"`
	AuditLogIndex     int64   `json:"audit_log_index,omitempty"`
	Result            string  `json:"result,omitempty"`
	Note              string  `json:"note,omitempty"`
}

// DriftBody is a drift entry: a re-measurement of a baseline's reference.
type DriftBody struct {
	Model            string       `json:"model"`
	SourceType       string       `json:"source_type"`
	BaselineLogIndex int64        `json:"baseline_log_index"`
	MethodVersion    string       `json:"method_version"`
	MethodLogIndex   int64        `json:"method_log_index"`
	RunID            int64        `json:"run_id"`
	CheckedAt        int64        `json:"checked_at"`
	Layers           []AuditLayer `json:"layers"`
	PDrift           *float64     `json:"p_drift"`
	Decision         string       `json:"decision"`
	KBF              *DriftKBF    `json:"kbf,omitempty"`
	// TriggerKind is why the check ran (scheduled, manual or
	// review_recheck); absent in entries logged before it was added.
	TriggerKind string `json:"trigger_kind,omitempty"`
}

// DriftKBF is the KBF self-agreement of a drift check.
type DriftKBF struct {
	P0Registered float64 `json:"p0_registered"`
	K            int     `json:"k"`
	N            int     `json:"n"`
	P0Remeasured float64 `json:"p0_remeasured"`
}

// Environments of an evaluation entry.
const (
	EvalEnvironmentSimulation = "simulation"
	EvalEnvironmentLab        = "lab"
)

// EvalBody is an eval entry: one accuracy evaluation scenario.
type EvalBody struct {
	EvalID           int64     `json:"eval_id"`
	Model            string    `json:"model"`
	MethodVersion    string    `json:"method_version"`
	MethodLogIndex   int64     `json:"method_log_index"`
	BaselineLogIndex int64     `json:"baseline_log_index"`
	Source           string    `json:"source"`
	Environment      string    `json:"environment"`
	Scenario         string    `json:"scenario"`
	Criterion        string    `json:"criterion"`
	N                int       `json:"n"`
	Detections       int       `json:"detections"`
	CILo             float64   `json:"ci_lo"`
	CIHi             float64   `json:"ci_hi"`
	PValues          []float64 `json:"p_values"`
	Aborted          int       `json:"aborted,omitempty"`
	// NotApplicable counts the runs a key whose aspect names a layer did
	// not count because that layer was not valid in them.
	NotApplicable int            `json:"not_applicable,omitempty"`
	DataSHA256    string         `json:"data_sha256,omitempty"`
	Bundle        *EvalBundleRef `json:"bundle,omitempty"`
}

// EvalBundleRef names the lab log an imported evaluation cites.
type EvalBundleRef struct {
	SourceOrigin             string  `json:"source_origin"`
	SourceVKey               string  `json:"source_vkey"`
	SourceCheckpointSize     int64   `json:"source_checkpoint_size"`
	SourceCheckpointRoot     string  `json:"source_checkpoint_root"`
	SourceMethodVersion      string  `json:"source_method_version"`
	SourceMethodLogIndex     int64   `json:"source_method_log_index"`
	SourceBaselineLogIndexes []int64 `json:"source_baseline_log_indexes"`
}

// AnchorBody is an anchor entry: the anchors of one checkpoint.
type AnchorBody struct {
	CheckpointSize   int64           `json:"checkpoint_size"`
	CheckpointSHA256 string          `json:"checkpoint_sha256"`
	Rekor            *RekorAnchorRef `json:"rekor"`
	OTS              []OTSAnchorRef  `json:"ots"`
}

// RekorAnchorRef is a Rekor anchor of a checkpoint.
type RekorAnchorRef struct {
	URL            string `json:"url"`
	UUID           string `json:"uuid"`
	LogIndex       int64  `json:"log_index"`
	IntegratedTime int64  `json:"integrated_time"`
}

// OTSAnchorRef is an OpenTimestamps submission of a checkpoint.
type OTSAnchorRef struct {
	Calendar    string `json:"calendar"`
	SubmittedAt int64  `json:"submitted_at"`
}

// AnnotationBody is an annotation entry about an earlier entry.
type AnnotationBody struct {
	TargetLogIndex int64  `json:"target_log_index"`
	Note           string `json:"note"`
	At             int64  `json:"at"`
}

// ExternalSubmissionBody is reserved for phase 5: an external runner's raw
// signed submission.
type ExternalSubmissionBody struct {
	RunnerID     string `json:"runner_id"`
	Owner        string `json:"owner"`
	PayloadB64   string `json:"payload_b64"`
	SignatureB64 string `json:"signature_b64"`
	PublicKeyB64 string `json:"public_key_b64"`
}

// Probe-result sources of the end-to-end runs (FpProbeResult.Source): the
// audited target, a channel diagnosis and a drift re-measurement.
const (
	sourceAudited = "audited"
	sourceChannel = "channel"
	sourceDrift   = "drift"
)

// ---------------------------------------------------------------------------
// Builders
// ---------------------------------------------------------------------------

// newMethodAppend is the method entry of v; supersedes is the version v
// replaced ("" for the first). The definition is checked against the suite
// hash first.
func newMethodAppend(v *model.FpMethodVersion, supersedes string) (LogAppend, error) {
	if _, err := LoadMethodDefinition(v); err != nil {
		return LogAppend{}, err
	}
	return LogAppend{
		Type: LogEntryMethod,
		Body: MethodBody{
			Version:           v.Version,
			SuiteHash:         strings.ToLower(v.SuiteHash),
			Definition:        json.RawMessage(v.Definition),
			ActivatedAt:       v.ActivatedAt,
			SupersedesVersion: supersedes,
		},
		Subject: "method:" + v.Version,
	}, nil
}

// newBaselineAppend is the baseline entry of b, an active baseline under
// method (logged at methodLogIndex), replacing the entry at
// supersedesLogIndex (-1 for none).
func newBaselineAppend(b *model.FpBaseline, method *model.FpMethodVersion, methodLogIndex, supersedesLogIndex int64) (LogAppend, error) {
	def, err := LoadMethodDefinition(method)
	if err != nil {
		return LogAppend{}, err
	}
	var data BaselineData
	if err := common.UnmarshalJsonStr(string(b.Data), &data); err != nil {
		return LogAppend{}, fmt.Errorf("fingerprint: decode baseline %d: %w", b.Id, err)
	}
	// The empty-answer rule and the derivation are read as written by
	// whichever code wrote them; a baseline that states no rule counts
	// empty FC answers as "other".
	var rules struct {
		FC *struct {
			EmptyRule string `json:"empty_rule"`
		} `json:"fc"`
		Derivation *struct {
			Rule string `json:"rule"`
		} `json:"derivation"`
	}
	if err := common.UnmarshalJsonStr(string(b.Data), &rules); err != nil {
		return LogAppend{}, fmt.Errorf("fingerprint: decode baseline %d: %w", b.Id, err)
	}
	canonical, err := CanonicalJSON(json.RawMessage(b.Data))
	if err != nil {
		return LogAppend{}, err
	}
	dataSum := sha256.Sum256(canonical)
	profile, err := common.Marshal(data.Profile)
	if err != nil {
		return LogAppend{}, err
	}
	var report CalibrationReport
	if b.Calibration != "" {
		if err := common.UnmarshalJsonStr(string(b.Calibration), &report); err != nil {
			return LogAppend{}, fmt.Errorf("fingerprint: decode the calibration of baseline %d: %w", b.Id, err)
		}
	}
	honest := report.Honest
	body := BaselineBody{
		BaselineID:     b.Id,
		Model:          b.ModelKey,
		SourceType:     b.SourceType,
		Vendor:         data.Vendor,
		Protocol:       string(data.Protocol),
		MethodVersion:  b.MethodVersion,
		MethodLogIndex: methodLogIndex,
		CapturedAt:     b.CapturedAt,
		Profile:        profile,
		DataSHA256:     hex.EncodeToString(dataSum[:]),
		Calibration: CalibrationPublic{
			HonestRuns:       honest.Runs,
			HonestFPR:        report.Acceptance.FPR,
			HonestFPRUpper95: report.Acceptance.FPRUpper95,
			PassRate:         honest.PassRate,
			Activatable: honest.PassRate > 0 && honest.Layers[judge.LayerKBF].Valid > 0 && honest.Layers[judge.LayerFC].Valid > 0 &&
				report.Acceptance.Refusal() == "",
			Distinguish: map[string]float64{},
		},
		SupersedesLogIndex: supersedesLogIndex,
	}
	maps.Copy(body.Calibration.Distinguish, report.Distinguish)
	if a := report.Acceptance; a.Gate != nil {
		body.Calibration.Acceptance = &CalibrationAcceptancePublic{MaxFPR: a.MaxFPR, HonestFPROK: a.HonestFPROK, Upper95OK: a.Upper95OK,
			InconclusiveRate: a.Gate.InconclusiveRate, MaxInconclusive: a.Gate.MaxInconclusive, InconclusiveOK: a.Gate.InconclusiveOK,
			Accepted: a.Gate.Accepted}
	}
	if data.L1 != nil {
		body.L1 = data.L1.Vector
	}
	if data.KBF != nil {
		body.KBF = &BaselineKBFPublic{
			P0: data.KBF.P0, KSelf: data.KBF.KSelf, NSelf: data.KBF.NSelf, R0: data.KBF.R0,
			ItemsPerRequest: data.KBF.ItemsPerRequest, BatchSize: def.Suite.KBF.BatchSize,
		}
	}
	if data.FC != nil {
		body.FC = &BaselineFCPublic{Questions: data.FC.Questions, Batches: slices.Clone(data.FC.BatchIDs), EmptyRule: "other"}
		if body.FC.Batches == nil {
			body.FC.Batches = []string{}
		}
		if rules.FC != nil && rules.FC.EmptyRule != "" {
			body.FC.EmptyRule = rules.FC.EmptyRule
		}
	}
	if rules.Derivation != nil {
		body.Revision = rules.Derivation.Rule
	}
	return LogAppend{Type: LogEntryBaseline, Body: body, ModelKey: b.ModelKey, Subject: baselineSubject(b.Id)}, nil
}

// newCalibrationEvalAppend is the eval entry of one calibration scenario of
// the baseline logged at baselineLogIndex. Its p-values are the scenario's
// p_audit values, ascending.
func newCalibrationEvalAppend(r *model.FpEvalResult, modelKey string, methodLogIndex, baselineLogIndex int64) (LogAppend, error) {
	var values calibrationValues
	if r.FprValues != "" {
		if err := common.UnmarshalJsonStr(string(r.FprValues), &values); err != nil {
			return LogAppend{}, fmt.Errorf("fingerprint: decode the p-values of evaluation result %d: %w", r.Id, err)
		}
	}
	pValues := slices.Clone(values.PAudit)
	if pValues == nil {
		pValues = []float64{}
	}
	slices.Sort(pValues)
	return LogAppend{
		Type: LogEntryEval,
		Body: EvalBody{
			EvalID:           r.Id,
			Model:            modelKey,
			MethodVersion:    r.MethodVersion,
			MethodLogIndex:   methodLogIndex,
			BaselineLogIndex: baselineLogIndex,
			Source:           EvalSourceCalibration,
			Environment:      EvalEnvironmentSimulation,
			Scenario:         r.Scenario,
			Criterion:        EvalEventResult + ":" + judge.ResultReject,
			N:                r.N,
			Detections:       r.Detections,
			CILo:             r.CiLo,
			CIHi:             r.CiHi,
			PValues:          pValues,
		},
		ModelKey: modelKey,
		Subject:  baselineSubject(r.BaselineId),
	}, nil
}

func baselineSubject(id int64) string {
	return "baseline:" + strconv.FormatInt(id, 10)
}

// ErrAuditNotLoggable wraps every refusal of AuditLogRefs and RunLogRefs:
// the log cannot back the audit (not initialized, or a cited method,
// baseline or batch is not logged).
var ErrAuditNotLoggable = errors.New("fingerprint: the transparency log cannot back this audit")

// AuditRefs are the log entries an audit cites.
type AuditRefs struct {
	MethodLogIndex   int64
	BaselineLogIndex int64
	BaselineSource   string
	// Batches are the item-bearing batches, in the run's order.
	Batches []AuditBatchRef
	// ConfirmOfLogIndex is the entry of the run a confirm run confirms, -1
	// for other kinds.
	ConfirmOfLogIndex int64
}

// AuditLogRefs returns the entries an audit about to start will cite, or a
// refusal wrapping ErrAuditNotLoggable: the log is not initialized, the
// method version or the baseline is not logged, or a batch is not committed
// or not active. It is the runner's start gate for every audit that will be
// logged, and reads with db: the run's start transaction (model.DB
// otherwise), since every statement of that transaction goes through it.
// Channel runs pass no batches: they reuse their trigger run's batches,
// which may be retired by then, and check those themselves.
func AuditLogRefs(db *gorm.DB, methodVersion string, baselineID int64, batchIDs []string) (AuditRefs, error) {
	state, err := model.GetFpLogState(db)
	if err != nil {
		return AuditRefs{}, err
	}
	if state == nil {
		return AuditRefs{}, fmt.Errorf("%w: %w", ErrAuditNotLoggable, ErrLogNotInitialized)
	}
	refs, err := resolveAuditRefs(db, methodVersion, baselineID, batchIDs, 0, true)
	refs.ConfirmOfLogIndex = model.FpLogIndexNone
	return refs, err
}

// RunLogRefs resolves the entries a finished run cites, from stored rows
// read with tx: the method entry of its version; the newest entry of its
// baseline made no later than its start (the first one when all are later);
// each item-bearing batch's commit; and for a confirm run the entry of the
// run it confirms. A missing one is an error wrapping ErrAuditNotLoggable.
func RunLogRefs(tx *gorm.DB, run *model.FpRun) (AuditRefs, error) {
	var batchIDs []string
	if run.BatchIds != "" {
		if err := common.UnmarshalJsonStr(string(run.BatchIds), &batchIDs); err != nil {
			return AuditRefs{}, fmt.Errorf("fingerprint: decode the batches of run %d: %w", run.Id, err)
		}
	}
	refs, err := resolveAuditRefs(tx, run.MethodVersion, run.BaselineId, batchIDs, run.StartedAt, false)
	if err != nil {
		return AuditRefs{}, err
	}
	refs.ConfirmOfLogIndex = model.FpLogIndexNone
	if run.Kind != model.FpRunKindConfirm {
		return refs, nil
	}
	index, err := model.GetFpRunLogIndex(tx, run.ConfirmOf)
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && index < 0 {
		return AuditRefs{}, fmt.Errorf("%w: run %d, which run %d confirms, is not logged", ErrAuditNotLoggable, run.ConfirmOf, run.Id)
	}
	if err != nil {
		return AuditRefs{}, err
	}
	refs.ConfirmOfLogIndex = index
	return refs, nil
}

// resolveAuditRefs finds the method, baseline and batch entries of an
// audit with db. startedAt > 0 picks the baseline entry in force then;
// checkUsable also refuses batches that are not active.
func resolveAuditRefs(db *gorm.DB, methodVersion string, baselineID int64, batchIDs []string, startedAt int64, checkUsable bool) (AuditRefs, error) {
	method, err := model.GetLatestFpLogEntry(db, model.FpLogEntryFilter{Type: string(LogEntryMethod), Subject: "method:" + methodVersion}, 0)
	if err != nil {
		return AuditRefs{}, err
	}
	if method == nil {
		return AuditRefs{}, fmt.Errorf("%w: method version %s is not logged", ErrAuditNotLoggable, methodVersion)
	}
	baselineFilter := model.FpLogEntryFilter{Type: string(LogEntryBaseline), Subject: baselineSubject(baselineID)}
	baseline, err := model.GetLatestFpLogEntry(db, baselineFilter, startedAt)
	if err != nil {
		return AuditRefs{}, err
	}
	if baseline == nil && startedAt > 0 {
		// An entry's time never goes back, so it can be later than the
		// clock that stamped the run's start (another node's clock ahead,
		// or this one stepped back). The run passed its start gate, so its
		// baseline was logged by then: when every entry of the baseline is
		// later than the start, the first one was in force.
		first, err := model.ListFpLogEntriesTx(db, baselineFilter, 1, 0)
		if err != nil {
			return AuditRefs{}, err
		}
		if len(first) > 0 {
			baseline = &first[0]
		}
	}
	if baseline == nil {
		return AuditRefs{}, fmt.Errorf("%w: baseline %d is not logged", ErrAuditNotLoggable, baselineID)
	}
	var envelope struct {
		Body struct {
			SourceType string `json:"source_type"`
		} `json:"body"`
	}
	if err := common.UnmarshalJsonStr(string(baseline.CanonicalJSON), &envelope); err != nil {
		return AuditRefs{}, fmt.Errorf("fingerprint: decode log entry %d: %w", baseline.LogIndex, err)
	}
	refs := AuditRefs{
		MethodLogIndex:   method.LogIndex,
		BaselineLogIndex: baseline.LogIndex,
		BaselineSource:   envelope.Body.SourceType,
		Batches:          []AuditBatchRef{},
	}
	batches, err := model.GetFpProbeBatchesTx(db, batchIDs)
	if err != nil {
		return AuditRefs{}, err
	}
	for _, id := range batchIDs {
		batch, ok := batches[id]
		if !ok {
			return AuditRefs{}, fmt.Errorf("%w: batch %s does not exist", ErrAuditNotLoggable, id)
		}
		if batch.Layer == LayerDisguise {
			continue
		}
		if batch.CommitLogIndex < 0 {
			return AuditRefs{}, fmt.Errorf("%w: batch %s is not committed", ErrAuditNotLoggable, id)
		}
		if checkUsable && batch.Status != model.FpBatchStatusActive {
			return AuditRefs{}, fmt.Errorf("%w: batch %s is %s", ErrAuditNotLoggable, id, batch.Status)
		}
		refs.Batches = append(refs.Batches, AuditBatchRef{BatchID: id, Layer: batch.Layer, CommitLogIndex: batch.CommitLogIndex})
	}
	return refs, nil
}

// BuildAuditBody is the audit entry of a finished run: its stored columns,
// the entries it cites (refs), its AuditRecord and the digest of its probe
// results. It is pure; the evaluation bundle uses it too.
func BuildAuditBody(run *model.FpRun, refs AuditRefs, record AuditRecord, rows []model.FpProbeResult) (AuditBody, error) {
	if !slices.Contains([]string{judge.ResultReject, judge.ResultPass, judge.ResultInconclusive}, run.Result) {
		return AuditBody{}, fmt.Errorf("fingerprint: run %d has no audit result (%q)", run.Id, run.Result)
	}
	results, err := ProbeResultsRoot(rows)
	if err != nil {
		return AuditBody{}, err
	}
	body := AuditBody{
		RunID:             run.Id,
		Kind:              run.Kind,
		Path:              run.Path,
		TriggerKind:       run.TriggerKind,
		Model:             run.ModelKey,
		RunnerID:          run.RunnerId,
		NetworkPolicy:     run.NetworkPolicy,
		MethodVersion:     run.MethodVersion,
		MethodLogIndex:    refs.MethodLogIndex,
		BaselineLogIndex:  refs.BaselineLogIndex,
		BaselineSource:    refs.BaselineSource,
		Batches:           slices.Clone(refs.Batches),
		ConfirmOfLogIndex: refs.ConfirmOfLogIndex,
		Seed:              cmp.Or(run.Seed, record.Seed),
		PlanHash:          cmp.Or(run.PlanHash, record.PlanHash),
		WindowStart:       cmp.Or(record.WindowStart, run.ScheduledAt),
		WindowEnd:         cmp.Or(record.WindowEnd, run.WindowEnd),
		StartedAt:         run.StartedAt,
		FinishedAt:        run.FinishedAt,
		ProbesSent:        run.ProbesSent,
		Fillers:           record.Requests.FillersSent,
		Result:            run.Result,
		DecisionReason:    run.DecisionReason,
		Layers:            []AuditLayer{},
		HardEvidence:      slices.Clone(record.Decision.HardEvidence),
		PurityFlags:       []PurityFlag{},
		Results:           results,
	}
	if body.Batches == nil {
		body.Batches = []AuditBatchRef{}
	}
	if body.HardEvidence == nil {
		body.HardEvidence = []string{}
	}
	slices.Sort(body.HardEvidence)
	if run.Status == model.FpRunStatusFailed || run.Status == model.FpRunStatusCancelled {
		body.AbortReason = run.DecisionReason
	}
	if run.ValidLayers > 0 {
		p := run.PAudit
		body.PAudit = &p
	}
	if body.Layers, err = auditLayers(record); err != nil {
		return AuditBody{}, err
	}
	if run.PurityFlags != "" {
		var flags []struct {
			Name  string   `json:"name"`
			Value *float64 `json:"value"`
		}
		if err := common.UnmarshalJsonStr(run.PurityFlags, &flags); err != nil {
			return AuditBody{}, fmt.Errorf("fingerprint: decode the purity flags of run %d: %w", run.Id, err)
		}
		for _, f := range flags {
			flag := PurityFlag{Flag: f.Name}
			if f.Value != nil {
				flag.Value = *f.Value
			}
			body.PurityFlags = append(body.PurityFlags, flag)
		}
		slices.SortStableFunc(body.PurityFlags, func(a, b PurityFlag) int { return cmp.Compare(a.Flag, b.Flag) })
	}
	if run.MixEstimate != "" {
		var mix MixPublic
		if err := common.UnmarshalJsonStr(run.MixEstimate, &mix); err != nil {
			return AuditBody{}, fmt.Errorf("fingerprint: decode the mix estimate of run %d: %w", run.Id, err)
		}
		body.Mix = &mix
	}
	if run.Attribution != "" {
		var attribution struct {
			Top string `json:"top"`
			OK  bool   `json:"ok"`
		}
		if err := common.UnmarshalJsonStr(run.Attribution, &attribution); err != nil {
			return AuditBody{}, fmt.Errorf("fingerprint: decode the attribution of run %d: %w", run.Id, err)
		}
		if attribution.OK && attribution.Top != "" {
			body.Attribution = &attribution.Top
		}
	}
	return body, nil
}

// auditLayers are the public layers of an audit record, in a fixed order,
// each with its role in the method.
func auditLayers(record AuditRecord) ([]AuditLayer, error) {
	type summary struct {
		layer, role string
		p           *float64
		valid       bool
		n           int
		detail      any
	}
	var layers []summary
	pIfValid := func(p float64, valid bool) *float64 {
		if !valid {
			return nil
		}
		return &p
	}
	if r := record.KBF; r != nil {
		valid := !r.Result.Inconclusive
		layers = append(layers, summary{LayerKBF, AuditModeScored, pIfValid(r.Result.P, valid), valid, r.Result.N, r})
	}
	if r := record.FC; r != nil {
		valid := !r.Result.Inconclusive
		detail := struct {
			BatchID string         `json:"batch_id"`
			Result  judge.FCResult `json:"result"`
		}{r.BatchID, r.Result}
		layers = append(layers, summary{LayerFC, AuditModeScored, pIfValid(r.Result.P, valid), valid, r.Result.Questions, detail})
	}
	if r := record.Lineup; r != nil {
		valid := !r.Result.Inconclusive
		detail := struct {
			BatchID  string             `json:"batch_id"`
			Evidence string             `json:"evidence"`
			Result   judge.LineupResult `json:"result"`
		}{r.BatchID, r.Evidence, r.Result}
		role := cmp.Or(record.Modes.Lineup, r.Evidence, AuditModeAdvisory)
		layers = append(layers, summary{LayerLineup, role, pIfValid(r.Result.P, valid), valid, r.Result.K, detail})
	}
	if r := record.L1; r != nil {
		detail := struct {
			Mode    string          `json:"mode"`
			Outcome judge.L1Outcome `json:"outcome"`
			Delta   int             `json:"delta"`
		}{r.Mode, r.Result.Outcome, r.Result.Delta}
		role := cmp.Or(record.Modes.L1, r.Mode, AuditModeFlagOnly)
		layers = append(layers, summary{LayerL1, role, nil, r.Result.Outcome != judge.L1Inconclusive, r.Result.Compared, detail})
	}
	if r := record.L0; r != nil {
		detail := struct {
			Verdict string `json:"verdict"`
			Reason  string `json:"reason"`
		}{r.Verdict, r.Reason}
		valid := slices.Contains([]probe.L0Verdict{probe.L0Verified, probe.L0Failed, probe.L0Mismatch}, probe.L0Verdict(r.Verdict))
		role := cmp.Or(record.Modes.L0, r.Mode, AuditModeFlagOnly)
		layers = append(layers, summary{LayerL0, role, nil, valid, 1, detail})
	}
	out := make([]AuditLayer, len(layers))
	for i, l := range layers {
		detail, err := common.Marshal(l.detail)
		if err != nil {
			return nil, err
		}
		out[i] = AuditLayer{Layer: l.layer, Role: l.role, P: l.p, Valid: l.valid, N: l.n, Detail: detail}
	}
	return out, nil
}

// NewAuditEntry is the audit entry of a finished run (subject run:<id>).
// It refuses lab runs, which reach a log only inside evaluation bundles,
// and drift runs, which are logged as drift entries. Channel runs carry
// their channel's anonymous label. Every read uses tx.
func NewAuditEntry(tx *gorm.DB, run *model.FpRun, record AuditRecord, rows []model.FpProbeResult) (LogAppend, error) {
	if run.NetworkPolicy == model.FpNetworkPolicyLab {
		return LogAppend{}, fmt.Errorf("fingerprint: lab run %d is never logged as an audit", run.Id)
	}
	if !slices.Contains([]string{model.FpRunKindE2E, model.FpRunKindConfirm, model.FpRunKindChannel}, run.Kind) {
		return LogAppend{}, fmt.Errorf("fingerprint: a %s run is not logged as an audit", run.Kind)
	}
	refs, err := RunLogRefs(tx, run)
	if err != nil {
		return LogAppend{}, err
	}
	body, err := BuildAuditBody(run, refs, record, rows)
	if err != nil {
		return LogAppend{}, err
	}
	if run.Path == model.FpPathChannel {
		if body.ChannelLabel, err = ChannelLabel(tx, run.ChannelId); err != nil {
			return LogAppend{}, err
		}
	}
	return LogAppend{Type: LogEntryAudit, Body: body, ModelKey: run.ModelKey, Subject: "run:" + strconv.FormatInt(run.Id, 10)}, nil
}

// probeResultLeaf is the leaf of one probe result in ResultsDigest: every
// column a verifier needs to recompute the layers, but no timing column,
// which is not needed and would fingerprint the traffic.
type probeResultLeaf struct {
	Layer           string  `json:"layer"`
	Source          string  `json:"source"`
	ProbeID         string  `json:"probe_id"`
	Round           int     `json:"round"`
	SampleIdx       int     `json:"sample_idx"`
	RequestIdx      int     `json:"request_idx"`
	AnswerNorm      string  `json:"answer_norm"`
	Valid           bool    `json:"valid"`
	Match           int8    `json:"match"`
	Category        string  `json:"category"`
	RankU           float64 `json:"rank_u"`
	InputTokens     int     `json:"input_tokens"`
	OutputTokens    int     `json:"output_tokens"`
	CachedTokens    int     `json:"cached_tokens"`
	ReasoningTokens int     `json:"reasoning_tokens"`
	SignatureCheck  string  `json:"signature_check"`
}

// ProbeResultsRoot is the digest of a run's audit results (sources audited
// and channel; drift and every other source are left out) under
// ResultsDigestSchemeV1: the RFC 6962 root of their canonical leaves,
// sorted by content only, so the order of rows does not matter.
func ProbeResultsRoot(rows []model.FpProbeResult) (ResultsDigest, error) {
	type leaf struct {
		row   *model.FpProbeResult
		bytes []byte
	}
	leaves := make([]leaf, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		if r.Source != sourceAudited && r.Source != sourceChannel {
			continue
		}
		b, err := CanonicalJSON(probeResultLeaf{
			Layer: r.Layer, Source: r.Source, ProbeID: r.ProbeId, Round: r.Round, SampleIdx: r.SampleIdx,
			RequestIdx: r.RequestIdx, AnswerNorm: r.AnswerNorm, Valid: r.Valid, Match: r.Match, Category: r.Category,
			RankU: r.RankU, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CachedTokens: r.CachedTokens,
			ReasoningTokens: r.ReasoningTokens, SignatureCheck: r.SignatureCheck,
		})
		if err != nil {
			return ResultsDigest{}, err
		}
		leaves = append(leaves, leaf{r, b})
	}
	slices.SortFunc(leaves, func(a, b leaf) int {
		return cmp.Or(
			cmp.Compare(a.row.Layer, b.row.Layer),
			cmp.Compare(a.row.Source, b.row.Source),
			cmp.Compare(a.row.Round, b.row.Round),
			cmp.Compare(a.row.RequestIdx, b.row.RequestIdx),
			cmp.Compare(a.row.SampleIdx, b.row.SampleIdx),
			cmp.Compare(a.row.ProbeId, b.row.ProbeId),
			bytes.Compare(a.bytes, b.bytes),
		)
	})
	data := make([][]byte, len(leaves))
	for i, l := range leaves {
		data[i] = l.bytes
	}
	root := MerkleRoot(data)
	return ResultsDigest{Count: len(data), Root: hex.EncodeToString(root[:]), Scheme: ResultsDigestSchemeV1}, nil
}

// ---------------------------------------------------------------------------
// Channel labels and public notes
// ---------------------------------------------------------------------------

// channelLabelDomain separates channel labels from every other use of the
// label key.
const channelLabelDomain = "fp-channel-label/v1\x00"

var errLabelKeyMismatch = common.NewMessage("The channel label key does not match its commitment")

// openedLabelKey is the label key opened from the sealed blob of the log
// state with the commitment it matched.
type openedLabelKey struct {
	sealed     string
	commitment string
	key        []byte
}

var labelKeyCache atomic.Pointer[openedLabelKey]

// labelKeyCommitment is hex SHA-256("fp-label-key/v1" || key), published
// in the genesis entry.
func labelKeyCommitment(key []byte) string {
	sum := sha256.Sum256(append([]byte("fp-label-key/v1"), key...))
	return hex.EncodeToString(sum[:])
}

// ChannelLabel is the anonymous public label of a channel:
// hex(HMAC-SHA256(label key, "fp-channel-label/v1\x00" + decimal id))[:8].
// The label key is read from the log state with db and opened with the data
// key; it must match the commitment of the genesis entry. An error must
// stop the caller: a label is never made with another key.
func ChannelLabel(db *gorm.DB, channelID int) (string, error) {
	state, err := model.GetFpLogState(db)
	if err != nil {
		return "", err
	}
	if state == nil {
		return "", ErrLogNotInitialized
	}
	opened := labelKeyCache.Load()
	if opened == nil || opened.sealed != state.LabelKeyEnc || opened.commitment != state.LabelKeyCommitment {
		key, err := Open(state.LabelKeyEnc)
		if err != nil {
			return "", err
		}
		if len(key) != 32 || !hmac.Equal([]byte(labelKeyCommitment(key)), []byte(state.LabelKeyCommitment)) {
			return "", errLabelKeyMismatch
		}
		opened = &openedLabelKey{sealed: state.LabelKeyEnc, commitment: state.LabelKeyCommitment, key: key}
		labelKeyCache.Store(opened)
	}
	mac := hmac.New(sha256.New, opened.key)
	mac.Write([]byte(channelLabelDomain + strconv.Itoa(channelID)))
	return hex.EncodeToString(mac.Sum(nil))[:8], nil
}

const (
	publicNoteMaxRunes = 500
	// Channel names and base-URL hosts shorter than this are too common to
	// refuse in text.
	publicNoteMinTerm = 4
)

var (
	errPublicNoteInvalid = common.NewMessage("A public note must be 1 to 500 characters of plain text")
	errPublicNoteLeaks   = common.NewMessage("A public note must not name a channel or an upstream address")
)

// ValidatePublicNote accepts 1..500 characters of plain text (no control
// characters but newlines) that contain no "://" and no channel name or
// channel base-URL host (with or without a scheme) of 4 or more characters,
// case-insensitive, so admin text in the log cannot reveal what spec §15.1
// keeps private.
func ValidatePublicNote(text string) error {
	if !utf8.ValidString(text) || strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > publicNoteMaxRunes {
		return errPublicNoteInvalid
	}
	for _, r := range text {
		if r != '\n' && unicode.IsControl(r) {
			return errPublicNoteInvalid
		}
	}
	lower := strings.ToLower(text)
	if strings.Contains(lower, "://") {
		return errPublicNoteLeaks
	}
	channels, err := model.ListFpChannelNames()
	if err != nil {
		return err
	}
	for _, channel := range channels {
		name := strings.ToLower(strings.TrimSpace(channel.Name))
		if utf8.RuneCountInString(name) >= publicNoteMinTerm && strings.Contains(lower, name) {
			return errPublicNoteLeaks
		}
		if channel.BaseURL == nil {
			continue
		}
		baseURL := strings.TrimSpace(*channel.BaseURL)
		if baseURL != "" && !strings.Contains(baseURL, "://") {
			// A base URL saved without a scheme still names its host.
			baseURL = "//" + baseURL
		}
		host := ""
		if u, err := url.Parse(baseURL); err == nil {
			host = u.Hostname()
		}
		if host == "" {
			// Unparsable: the text between the scheme and the first '/'.
			_, rest, _ := strings.Cut(baseURL, "//")
			host, _, _ = strings.Cut(rest, "/")
		}
		host = strings.ToLower(host)
		if utf8.RuneCountInString(host) >= publicNoteMinTerm && strings.Contains(lower, host) {
			return errPublicNoteLeaks
		}
	}
	return nil
}
