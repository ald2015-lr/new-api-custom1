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

package main

// entries.go mirrors the entry format of the log (schema fp-log/v1): the
// envelope, the bodies fpverify checks, the leaf hash and the semantic
// rules of verify-log --full, which also apply to single entries.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"slices"

	"golang.org/x/mod/sumdb/tlog"
)

const entrySchemaV1 = "fp-log/v1"

// Entry types.
const (
	typeKeys        = "keys"
	typeMethod      = "method"
	typeBaseline    = "baseline"
	typeBatchCommit = "batch_commit"
	typeBatchReveal = "batch_reveal"
	typeAudit       = "audit"
	typeStateChange = "state_change"
	typeIncident    = "incident"
	typeDrift       = "drift"
	typeEval        = "eval"
	typeAnchor      = "anchor"
	typeAnnotation  = "annotation"
	// Reserved for later phases; known, but nothing appends them yet.
	typeExternalSubmission = "external_submission"
	typeSentinelReveal     = "sentinel_reveal"
)

var knownEntryTypes = []string{
	typeKeys, typeMethod, typeBaseline, typeBatchCommit, typeBatchReveal, typeAudit, typeStateChange,
	typeIncident, typeDrift, typeEval, typeAnchor, typeAnnotation, typeExternalSubmission, typeSentinelReveal,
}

// Audit kinds and the values the rules refer to.
const (
	auditKindE2E     = "e2e"
	auditKindConfirm = "confirm"
	auditKindChannel = "channel"
	auditKindDrift   = "drift"
	policyLab        = "lab"
	resultAborted    = "ABORTED"

	evalSourceCalibration = "calibration"
	evalSourceE2E         = "e2e_evaluation"
	evalEnvironmentLab    = "lab"
)

var hex64Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// entryView is an entry as the log serves it, with its exact bytes.
type entryView struct {
	Index         int64  `json:"index"`
	Type          string `json:"type"`
	LeafHash      string `json:"leaf_hash"`
	CanonicalJSON string `json:"canonical_json"`
	CreatedAt     int64  `json:"created_at"`
}

// entriesPage is a page of entries.
type entriesPage struct {
	Entries  []entryView `json:"entries"`
	NextFrom int64       `json:"next_from"`
	TreeSize int64       `json:"tree_size"`
}

// logEntry is an entry whose bytes passed parseEntry.
type logEntry struct {
	Index     int64
	Type      string
	Time      int64
	Body      rawJSON
	Canonical []byte
	Leaf      tlog.Hash
}

// envelope is the canonical JSON of every entry.
type envelope struct {
	Schema string  `json:"schema"`
	Type   string  `json:"type"`
	Time   int64   `json:"time"`
	Body   rawJSON `json:"body"`
}

// parseEntry checks a served entry: its bytes are canonical JSON, its leaf
// hash is SHA-256(0x00 || bytes) and the served hash, and its envelope is
// a fp-log/v1 envelope of a known type, the served one.
func parseEntry(v entryView) (*logEntry, error) {
	b := []byte(v.CanonicalJSON)
	if !isCanonical(b) {
		return nil, fmt.Errorf("entry %d is not canonical JSON", v.Index)
	}
	leaf := tlog.RecordHash(b)
	if hex.EncodeToString(leaf[:]) != v.LeafHash {
		return nil, fmt.Errorf("entry %d: the served leaf hash %s is not SHA-256(0x00 || entry) %s", v.Index, v.LeafHash, hex.EncodeToString(leaf[:]))
	}
	e, err := parseEnvelope(v.Index, b, leaf)
	if err != nil {
		return nil, err
	}
	if e.Type != v.Type {
		return nil, fmt.Errorf("entry %d is served as %q but is %q", v.Index, v.Type, e.Type)
	}
	return e, nil
}

// parseEnvelope decodes the canonical bytes b of entry index, with leaf
// hash leaf: a fp-log/v1 envelope of a known type with a body.
func parseEnvelope(index int64, b []byte, leaf tlog.Hash) (*logEntry, error) {
	var env envelope
	if err := decodeJSONStrict(b, &env); err != nil {
		return nil, fmt.Errorf("entry %d is not a log envelope: %w", index, err)
	}
	if env.Schema != entrySchemaV1 {
		return nil, fmt.Errorf("entry %d has schema %q, not %s", index, env.Schema, entrySchemaV1)
	}
	if !slices.Contains(knownEntryTypes, env.Type) {
		return nil, fmt.Errorf("entry %d has the unknown type %q", index, env.Type)
	}
	if len(env.Body) == 0 || string(env.Body) == "null" {
		return nil, fmt.Errorf("entry %d has no body", index)
	}
	return &logEntry{Index: index, Type: env.Type, Time: env.Time, Body: env.Body, Canonical: b, Leaf: leaf}, nil
}

// body decodes the entry's body into out.
func (e *logEntry) body(out any) error {
	if err := decodeJSON(e.Body, out); err != nil {
		return fmt.Errorf("entry %d: the %s body does not decode: %w", e.Index, e.Type, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Bodies
// ---------------------------------------------------------------------------

type keysBody struct {
	Origin             string          `json:"origin"`
	LogVerifierKeys    []string        `json:"log_verifier_keys"`
	AnchorKeys         []anchorKeyBody `json:"anchor_keys"`
	Change             string          `json:"change"`
	Reason             string          `json:"reason"`
	LabelScheme        string          `json:"label_scheme"`
	LabelKeyCommitment string          `json:"label_key_commitment"`
	Rekor              *rekorTarget    `json:"rekor"`
	OTSCalendars       []string        `json:"ots_calendars"`
}

type anchorKeyBody struct {
	Algorithm    string `json:"algorithm"`
	PublicKeyDER string `json:"public_key_der"`
	KeyID        string `json:"key_id"`
}

type rekorTarget struct {
	URL   string `json:"url"`
	LogID string `json:"log_id"`
}

type methodBody struct {
	Version           string  `json:"version"`
	SuiteHash         string  `json:"suite_hash"`
	Definition        rawJSON `json:"definition"`
	ActivatedAt       int64   `json:"activated_at"`
	SupersedesVersion string  `json:"supersedes_version"`
}

// methodDefinition is the part of a method definition fpverify reads: the
// evaluation criteria of the audit suite.
type methodDefinition struct {
	Version string `json:"version"`
	Suite   struct {
		Audit *struct {
			Evaluation map[string]string `json:"evaluation"`
		} `json:"audit"`
	} `json:"suite"`
}

type baselineBody struct {
	BaselineID     int64  `json:"baseline_id"`
	Model          string `json:"model"`
	SourceType     string `json:"source_type"`
	MethodVersion  string `json:"method_version"`
	MethodLogIndex int64  `json:"method_log_index"`
	DataSHA256     string `json:"data_sha256"`
}

type batchCommitBody struct {
	BatchID          string `json:"batch_id"`
	Layer            string `json:"layer"`
	Model            string `json:"model"`
	BaselineID       int64  `json:"baseline_id"`
	BaselineLogIndex int64  `json:"baseline_log_index"`
	MethodVersion    string `json:"method_version"`
	ItemCount        int    `json:"item_count"`
	MerkleRoot       string `json:"merkle_root"`
	MaxUses          int    `json:"max_uses"`
	MaxDays          int    `json:"max_days"`
	RevealDelayDays  int    `json:"reveal_delay_days"`
}

type batchRevealBody struct {
	BatchID        string  `json:"batch_id"`
	CommitLogIndex int64   `json:"commit_log_index"`
	MerkleRoot     string  `json:"merkle_root"`
	ActivatedAt    int64   `json:"activated_at"`
	RetiredAt      int64   `json:"retired_at"`
	Uses           int     `json:"uses"`
	Content        rawJSON `json:"content"`
}

type batchContent struct {
	BatchID       string    `json:"batch_id"`
	Layer         string    `json:"layer"`
	ModelKey      string    `json:"model_key"`
	Nonce         string    `json:"nonce"`
	MethodVersion string    `json:"method_version"`
	Items         []rawJSON `json:"items"`
}

// auditBody is the whole audit record of the log (the gateway's
// AuditBody): the audit entries' body, and each run of an evaluation
// bundle, whose canonical bytes it must give back (checkEvalBundleForm).
type auditBody struct {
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
	Batches           []auditBatchRef `json:"batches"`
	ConfirmOfLogIndex int64           `json:"confirm_of_log_index"`
	Seed              string          `json:"seed"`
	PlanHash          string          `json:"plan_hash"`
	WindowStart       int64           `json:"window_start"`
	WindowEnd         int64           `json:"window_end"`
	StartedAt         int64           `json:"started_at"`
	FinishedAt        int64           `json:"finished_at"`
	ProbesSent        int             `json:"probes_sent"`
	Fillers           *int            `json:"fillers,omitempty"`
	Result            string          `json:"result"`
	DecisionReason    string          `json:"decision_reason"`
	AbortReason       string          `json:"abort_reason,omitempty"`
	PAudit            *float64        `json:"p_audit"`
	Layers            []auditLayer    `json:"layers"`
	HardEvidence      []string        `json:"hard_evidence"`
	PurityFlags       []purityFlag    `json:"purity_flags"`
	Mix               *mixPublic      `json:"mix,omitempty"`
	Attribution       *string         `json:"attribution,omitempty"`
	Results           resultsDigest   `json:"results"`
}

type auditBatchRef struct {
	BatchID        string `json:"batch_id"`
	Layer          string `json:"layer"`
	CommitLogIndex int64  `json:"commit_log_index"`
}

// auditLayer is one layer of an audit; P is null for L1 and L0 and for an
// invalid layer.
type auditLayer struct {
	Layer  string   `json:"layer"`
	Role   string   `json:"role"`
	P      *float64 `json:"p"`
	Valid  bool     `json:"valid"`
	N      int      `json:"n"`
	Detail rawJSON  `json:"detail"`
}

// purityFlag is a public purity flag; its value is null, a number or a
// string.
type purityFlag struct {
	Flag  string  `json:"flag"`
	Value rawJSON `json:"value"`
}

// mixPublic is a run's substitution-rate estimate.
type mixPublic struct {
	Eps      *float64 `json:"eps,omitempty"`
	EpsMin   *float64 `json:"eps_min,omitempty"`
	EpsMax   *float64 `json:"eps_max,omitempty"`
	Lo       float64  `json:"lo"`
	Hi       float64  `json:"hi"`
	G1Source string   `json:"g1_source,omitempty"`
}

// resultsDigest commits an audit to its probe results.
type resultsDigest struct {
	Count  int    `json:"count"`
	Root   string `json:"root"`
	Scheme string `json:"scheme"`
}

type stateChangeBody struct {
	Model            string  `json:"model"`
	AuditLogIndexes  []int64 `json:"audit_log_indexes"`
	BaselineLogIndex int64   `json:"baseline_log_index"`
	// WindowDays is the state's look-back window of a model audited every
	// N days; absent for a model audited daily (7 days).
	WindowDays *int `json:"window_days"`
}

type driftBody struct {
	Model            string `json:"model"`
	BaselineLogIndex int64  `json:"baseline_log_index"`
	MethodVersion    string `json:"method_version"`
	MethodLogIndex   int64  `json:"method_log_index"`
}

type evalBody struct {
	EvalID           int64          `json:"eval_id"`
	Model            string         `json:"model"`
	MethodVersion    string         `json:"method_version"`
	MethodLogIndex   int64          `json:"method_log_index"`
	BaselineLogIndex int64          `json:"baseline_log_index"`
	Source           string         `json:"source"`
	Environment      string         `json:"environment"`
	Scenario         string         `json:"scenario"`
	Criterion        string         `json:"criterion"`
	N                int            `json:"n"`
	Detections       int            `json:"detections"`
	CILo             float64        `json:"ci_lo"`
	CIHi             float64        `json:"ci_hi"`
	PValues          []float64      `json:"p_values"`
	Aborted          int            `json:"aborted"`
	NotApplicable    int            `json:"not_applicable"`
	DataSHA256       string         `json:"data_sha256"`
	Bundle           *evalBundleRef `json:"bundle"`
}

type evalBundleRef struct {
	SourceOrigin             string  `json:"source_origin"`
	SourceVKey               string  `json:"source_vkey"`
	SourceCheckpointSize     int64   `json:"source_checkpoint_size"`
	SourceCheckpointRoot     string  `json:"source_checkpoint_root"`
	SourceMethodVersion      string  `json:"source_method_version"`
	SourceMethodLogIndex     int64   `json:"source_method_log_index"`
	SourceBaselineLogIndexes []int64 `json:"source_baseline_log_indexes"`
}

type anchorBody struct {
	CheckpointSize   int64           `json:"checkpoint_size"`
	CheckpointSHA256 string          `json:"checkpoint_sha256"`
	Rekor            *rekorAnchorRef `json:"rekor"`
	OTS              []otsAnchorRef  `json:"ots"`
}

type rekorAnchorRef struct {
	URL            string `json:"url"`
	UUID           string `json:"uuid"`
	LogIndex       int64  `json:"log_index"`
	IntegratedTime int64  `json:"integrated_time"`
}

type otsAnchorRef struct {
	Calendar    string `json:"calendar"`
	SubmittedAt int64  `json:"submitted_at"`
}

type annotationBody struct {
	TargetLogIndex int64  `json:"target_log_index"`
	Note           string `json:"note"`
	At             int64  `json:"at"`
}

// ---------------------------------------------------------------------------
// Rules
// ---------------------------------------------------------------------------

// entryLookup returns an earlier entry the rules cite, already checked
// (canonical bytes and leaf hash, and included in the verified tree).
type entryLookup func(index int64) (*logEntry, error)

// citedEntry returns entry index, which must lie before entry before and
// have type typ.
func citedEntry(lookup entryLookup, index, before int64, typ, what string) (*logEntry, error) {
	if index < 0 || index >= before {
		return nil, fmt.Errorf("entry %d cites %s %d, which is not an earlier entry", before, what, index)
	}
	cited, err := lookup(index)
	if err != nil {
		return nil, err
	}
	if cited.Type != typ {
		return nil, fmt.Errorf("entry %d cites %s %d, which is a %s entry, not %s", before, what, index, cited.Type, typ)
	}
	return cited, nil
}

// citedMethod returns the method entry index cited by entry before, which
// must be of version.
func citedMethod(lookup entryLookup, index, before int64, version string) (*methodBody, error) {
	cited, err := citedEntry(lookup, index, before, typeMethod, "method entry")
	if err != nil {
		return nil, err
	}
	var m methodBody
	if err := cited.body(&m); err != nil {
		return nil, err
	}
	if m.Version != version {
		return nil, fmt.Errorf("entry %d cites method entry %d of version %s for version %s", before, index, m.Version, version)
	}
	return &m, nil
}

// checkKeysEntry checks a keys entry of the log origin: genesis at index 0
// only, at least one log key.
func checkKeysEntry(e *logEntry, origin string) (*keysBody, error) {
	var k keysBody
	if err := e.body(&k); err != nil {
		return nil, err
	}
	if k.Origin != origin {
		return nil, fmt.Errorf("keys entry %d names origin %q, not %q", e.Index, k.Origin, origin)
	}
	if (e.Index == 0) != (k.Change == "genesis") {
		return nil, fmt.Errorf("keys entry %d records the change %q; only entry 0 is the genesis", e.Index, k.Change)
	}
	if len(k.LogVerifierKeys) == 0 {
		return nil, fmt.Errorf("keys entry %d lists no log key", e.Index)
	}
	return &k, nil
}

// checkMethodEntry checks that a method entry's suite hash is SHA-256 of
// its canonical definition.
func checkMethodEntry(e *logEntry) error {
	var m methodBody
	if err := e.body(&m); err != nil {
		return err
	}
	definition, err := canonicalize(m.Definition)
	if err != nil {
		return fmt.Errorf("method entry %d: the definition is not canonical JSON: %w", e.Index, err)
	}
	sum := sha256.Sum256(definition)
	if hex.EncodeToString(sum[:]) != m.SuiteHash {
		return fmt.Errorf("method entry %d: suite hash %s is not SHA-256 of the definition (%s)", e.Index, m.SuiteHash, hex.EncodeToString(sum[:]))
	}
	return nil
}

// checkAuditEntry checks what an audit entry cites: a method entry of its
// version, a baseline entry, a batch_commit entry of each batch, all
// earlier, and for a confirm run an earlier audit. No audit is a lab run, a
// drift run or an ABORTED result. It returns the body for the batch rules.
func checkAuditEntry(e *logEntry, lookup entryLookup) (*auditBody, error) {
	var a auditBody
	if err := e.body(&a); err != nil {
		return nil, err
	}
	if err := checkAuditOwn(e.Index, &a); err != nil {
		return nil, err
	}
	if _, err := citedMethod(lookup, a.MethodLogIndex, e.Index, a.MethodVersion); err != nil {
		return nil, err
	}
	if _, err := citedEntry(lookup, a.BaselineLogIndex, e.Index, typeBaseline, "baseline entry"); err != nil {
		return nil, err
	}
	for _, b := range a.Batches {
		commit, err := citedEntry(lookup, b.CommitLogIndex, e.Index, typeBatchCommit, "batch_commit entry")
		if err != nil {
			return nil, err
		}
		var c batchCommitBody
		if err := commit.body(&c); err != nil {
			return nil, err
		}
		if c.BatchID != b.BatchID || c.Layer != b.Layer {
			return nil, fmt.Errorf("audit entry %d cites batch %s (%s) at entry %d, which commits batch %s (%s)", e.Index, b.BatchID, b.Layer, b.CommitLogIndex, c.BatchID, c.Layer)
		}
	}
	if a.Kind == auditKindConfirm {
		if _, err := citedEntry(lookup, a.ConfirmOfLogIndex, e.Index, typeAudit, "confirmed audit entry"); err != nil {
			return nil, err
		}
	}
	return &a, nil
}

// checkAuditOwn checks the rules of an audit entry that need no other
// entry: no lab run, no drift run, no ABORTED result, a known kind, and no
// negative filler count.
func checkAuditOwn(index int64, a *auditBody) error {
	switch {
	case a.Fillers != nil && *a.Fillers < 0:
		return fmt.Errorf("audit entry %d states %d fillers", index, *a.Fillers)
	case a.NetworkPolicy == policyLab:
		return fmt.Errorf("audit entry %d is a lab run", index)
	case a.Kind == auditKindDrift:
		return fmt.Errorf("audit entry %d is a drift run", index)
	case a.Result == resultAborted:
		return fmt.Errorf("audit entry %d has the result ABORTED", index)
	case !slices.Contains([]string{auditKindE2E, auditKindConfirm, auditKindChannel}, a.Kind):
		return fmt.Errorf("audit entry %d has the unknown kind %q", index, a.Kind)
	}
	return nil
}

// countsAgainstUses reports whether an audit of kind uses its batches: e2e
// and confirm runs do, channel diagnoses reuse their trigger's probes.
func countsAgainstUses(kind string) bool {
	return kind == auditKindE2E || kind == auditKindConfirm
}

// checkDriftEntry checks that a drift entry cites an earlier baseline and
// method entry.
func checkDriftEntry(e *logEntry, lookup entryLookup) error {
	var d driftBody
	if err := e.body(&d); err != nil {
		return err
	}
	if _, err := citedEntry(lookup, d.BaselineLogIndex, e.Index, typeBaseline, "baseline entry"); err != nil {
		return err
	}
	_, err := citedMethod(lookup, d.MethodLogIndex, e.Index, d.MethodVersion)
	return err
}

// checkStateChangeEntry checks that a state_change entry cites only
// earlier audit entries, and a window_days it states is a positive number
// of days.
func checkStateChangeEntry(e *logEntry, lookup entryLookup) error {
	var s stateChangeBody
	if err := e.body(&s); err != nil {
		return err
	}
	if s.WindowDays != nil && *s.WindowDays < 1 {
		return fmt.Errorf("entry %d: the state_change window_days %d is not a positive number of days", e.Index, *s.WindowDays)
	}
	for _, index := range s.AuditLogIndexes {
		if _, err := citedEntry(lookup, index, e.Index, typeAudit, "audit entry"); err != nil {
			return err
		}
	}
	return nil
}

// checkEvalEntry checks an eval entry: its own rules (checkEvalOwn), an
// earlier method entry of its version and, for a calibration, an earlier
// baseline entry, for an end-to-end evaluation the method's criterion for
// its scenario.
func checkEvalEntry(e *logEntry, lookup entryLookup) error {
	var v evalBody
	if err := e.body(&v); err != nil {
		return err
	}
	if err := checkEvalOwn(e.Index, &v); err != nil {
		return err
	}
	method, err := citedMethod(lookup, v.MethodLogIndex, e.Index, v.MethodVersion)
	if err != nil {
		return err
	}
	switch v.Source {
	case evalSourceCalibration:
		if _, err := citedEntry(lookup, v.BaselineLogIndex, e.Index, typeBaseline, "baseline entry"); err != nil {
			return err
		}
	case evalSourceE2E:
		var definition methodDefinition
		if err := decodeJSON(method.Definition, &definition); err != nil {
			return fmt.Errorf("eval entry %d: the cited method definition does not decode: %w", e.Index, err)
		}
		if definition.Suite.Audit == nil || definition.Suite.Audit.Evaluation[v.Scenario] == "" {
			return fmt.Errorf("eval entry %d: method %s has no criterion for %s", e.Index, v.MethodVersion, v.Scenario)
		}
		if want := definition.Suite.Audit.Evaluation[v.Scenario]; v.Criterion != want {
			return fmt.Errorf("eval entry %d has the criterion %q; method %s states %q for %s", e.Index, v.Criterion, v.MethodVersion, want, v.Scenario)
		}
	}
	return nil
}

// checkEvalOwn checks the rules of an eval entry that need no other entry:
// a known source; the interval is the 95 % Clopper–Pearson interval of
// (detections, n) within 1e-9, with at most n p-values in ascending order;
// an end-to-end evaluation ran in the lab and names its bundle by a 64-hex
// data hash.
func checkEvalOwn(index int64, v *evalBody) error {
	switch v.Source {
	case evalSourceCalibration:
	case evalSourceE2E:
		if v.Environment != evalEnvironmentLab {
			return fmt.Errorf("eval entry %d is an end-to-end evaluation in the %q environment, not lab", index, v.Environment)
		}
		if !hex64Pattern.MatchString(v.DataSHA256) {
			return fmt.Errorf("eval entry %d has no 64-hex data_sha256", index)
		}
		if v.Bundle == nil {
			return fmt.Errorf("eval entry %d names no evaluation bundle", index)
		}
	default:
		return fmt.Errorf("eval entry %d has the unknown source %q", index, v.Source)
	}
	lo, hi, ok := clopperPearson95(v.Detections, v.N)
	if !ok {
		return fmt.Errorf("eval entry %d has %d detections in %d runs", index, v.Detections, v.N)
	}
	if math.Abs(lo-v.CILo) > cpTolerance || math.Abs(hi-v.CIHi) > cpTolerance {
		return fmt.Errorf("eval entry %d states the interval (%v, %v); the 95%% Clopper–Pearson interval of %d in %d is (%v, %v)",
			index, v.CILo, v.CIHi, v.Detections, v.N, lo, hi)
	}
	if len(v.PValues) > v.N {
		return fmt.Errorf("eval entry %d has %d p-values for %d runs", index, len(v.PValues), v.N)
	}
	for i := 1; i < len(v.PValues); i++ {
		if v.PValues[i] < v.PValues[i-1] {
			return fmt.Errorf("eval entry %d: the p-values are not in ascending order", index)
		}
	}
	return nil
}

// decodeBase64 decodes standard base64.
func decodeBase64(text string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(text)
}

// ---------------------------------------------------------------------------
// In-memory trees
// ---------------------------------------------------------------------------

// memoryTree is an RFC 6962 tree held in memory, in tlog's storage layout.
type memoryTree struct {
	stored []tlog.Hash
	size   int64
}

func (m *memoryTree) ReadHashes(indexes []int64) ([]tlog.Hash, error) {
	out := make([]tlog.Hash, len(indexes))
	for i, index := range indexes {
		if index < 0 || index >= int64(len(m.stored)) {
			return nil, fmt.Errorf("stored hash %d is not written", index)
		}
		out[i] = m.stored[index]
	}
	return out, nil
}

// addLeafHash appends a record by its leaf hash.
func (m *memoryTree) addLeafHash(leaf tlog.Hash) error {
	hashes, err := tlog.StoredHashesForRecordHash(m.size, leaf, m)
	if err != nil {
		return err
	}
	m.stored = append(m.stored, hashes...)
	m.size++
	return nil
}

// root returns the tree hash.
func (m *memoryTree) root() (tlog.Hash, error) {
	return tlog.TreeHash(m.size, m)
}
