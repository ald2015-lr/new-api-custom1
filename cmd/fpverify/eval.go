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

// eval.go re-implements the end-to-end evaluation contract of the log
// apart from the gateway's code: the lab evidence bundle
// (fp-eval-bundle/v2), its pre-registered scenario manifest, the evaluation
// keys, the criterion grammar (fp-eval-criterion/v1) and the counting rule
// v2; and runs verify-eval, which holds an eval entry to the bundle it
// names.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/mod/sumdb/note"
	"golang.org/x/mod/sumdb/tlog"
)

const (
	evalBundleSchemaV2 = "fp-eval-bundle/v2"
	// evalManifestSchemaV1 is the schema member of a scenario manifest.
	evalManifestSchemaV1 = "fp-eval-manifest/v1"
	// evalManifestNotePrefix starts the note of the annotation of the
	// method entry that registers a manifest, followed by its hex SHA-256.
	evalManifestNotePrefix = "eval_manifest sha256:"
	// evalScenarioProbeAware is the one scenario whose runs send fillers.
	evalScenarioProbeAware = "probe_aware"
	// evalBundleMaxBytes is the largest bundle a log imports.
	evalBundleMaxBytes = 16 << 20
	// evalBundleSubjectPrefix starts the subject of a bundle's eval
	// entries, followed by the bundle's data_sha256.
	evalBundleSubjectPrefix = "bundle:"
	// evalKeyMaxBytes is the longest evaluation key.
	evalKeyMaxBytes = 64
	// triggerKindEval is the trigger of a lab evaluation run.
	triggerKindEval = "eval"
)

// The parts of an evaluation key "<scenario>" or "<scenario>/<aspect>".
// The gateway also limits the scenario to its harness's scenario names;
// fpverify checks the grammar the log publishes, and every key comes from
// a logged method definition anyway.
var (
	evalScenarioPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,47}$`)
	evalAspectPattern   = regexp.MustCompile(`^[a-z0-9_]{1,15}$`)
)

// ---------------------------------------------------------------------------
// The bundle
// ---------------------------------------------------------------------------

// evalBundle is a lab evidence bundle: every finished lab evaluation run of
// one model under one method version, the summary of every evaluation key
// of the method, and the source-log entries the runs cite with inclusion
// proofs. The file is its canonical JSON; its SHA-256 is the data_sha256
// of the eval entries that log it.
type evalBundle struct {
	Schema        string               `json:"schema"`
	Environment   string               `json:"environment"`
	CreatedAt     int64                `json:"created_at"`
	Model         string               `json:"model"`
	MethodVersion string               `json:"method_version"`
	Manifest      string               `json:"manifest"`
	Source        evalBundleSource     `json:"source"`
	Scenarios     []evalBundleScenario `json:"scenarios"`
	Runs          []evalBundleRun      `json:"runs"`
	UnsentRunIDs  []int64              `json:"unsent_run_ids"`
}

// evalBundleSource is the log the runs cite: its origin, the verifier key
// that signed the checkpoint, and the cited entries by index.
type evalBundleSource struct {
	Origin     string            `json:"origin"`
	VKey       string            `json:"vkey"`
	Checkpoint string            `json:"checkpoint"`
	Entries    []evalBundleEntry `json:"entries"`
}

// evalBundleEntry is one source-log entry with its inclusion proof (hex
// hashes) under the source checkpoint.
type evalBundleEntry struct {
	Index         int64    `json:"index"`
	CanonicalJSON string   `json:"canonical_json"`
	Proof         []string `json:"proof"`
}

// evalBundleRun is one run that sent a probe: its scenario tag and its
// audit record.
type evalBundleRun struct {
	Scenario string    `json:"scenario"`
	Audit    auditBody `json:"audit"`
}

// evalBundleScenario is the summary of one evaluation key.
type evalBundleScenario struct {
	Key                 string    `json:"key"`
	Criterion           string    `json:"criterion"`
	N                   int       `json:"n"`
	Detections          int       `json:"detections"`
	CILo                float64   `json:"ci_lo"`
	CIHi                float64   `json:"ci_hi"`
	PValues             []float64 `json:"p_values"`
	RunIDs              []int64   `json:"run_ids"`
	AbortedRunIDs       []int64   `json:"aborted_run_ids"`
	NotApplicableRunIDs []int64   `json:"not_applicable_run_ids"`
}

// ---------------------------------------------------------------------------
// Keys, criteria and the counting rule
// ---------------------------------------------------------------------------

// parseEvalKey returns the scenario part of an evaluation key: the tag of
// the runs the key counts. A key is at most 64 bytes.
func parseEvalKey(key string) (string, error) {
	scenario, _, err := parseEvalKeyParts(key)
	return scenario, err
}

// parseEvalKeyParts splits an evaluation key into its scenario and aspect
// ("" for none).
func parseEvalKeyParts(key string) (string, string, error) {
	scenario, aspect, hasAspect := strings.Cut(key, "/")
	if len(key) > evalKeyMaxBytes || !evalScenarioPattern.MatchString(scenario) || hasAspect && !evalAspectPattern.MatchString(aspect) {
		return "", "", fmt.Errorf("the evaluation key %q is not <scenario> or <scenario>/<aspect>", key)
	}
	return scenario, aspect, nil
}

// evalLayerAspects are the aspects that name a layer: a key with one counts
// only the runs whose audit record has that layer valid.
var evalLayerAspects = []string{"l1", "l0", "lineup", "kbf", "fc"}

// evalScenarioBase is the base name of a scenario tag: its part before the
// first "-".
func evalScenarioBase(scenario string) string {
	base, _, _ := strings.Cut(scenario, "-")
	return base
}

// Events of fp-eval-criterion/v1.
const (
	evalEventResult = "result"    // result:<R>: the audit result is R
	evalEventHard   = "hard"      // hard:<code>: code is among the hard evidence
	evalEventFlag   = "flag"      // flag:<name>: the audit carries the purity flag
	evalEventLayerP = "layer_p<=" // layer_p<=<layer>:<x>: the layer's p is at most x
)

// evalResults are the results a result event may name.
var evalResults = []string{"REJECT", "PASS", "INCONCLUSIVE"}

// evalPLayers are the layers a layer_p<= event may name: those whose audit
// record carries a p. L1 and L0 give an outcome, never a p.
var evalPLayers = []string{"kbf", "fc", "lineup"}

// evalEvent is one event of a criterion: its kind, the result, code, flag
// or layer it names, and the level x of a layer_p<= event.
type evalEvent struct {
	kind string
	name string
	maxP float64
}

// parseEvalCriterion parses a fp-eval-criterion/v1 text: events joined by
// "|", without white space; result:<REJECT|PASS|INCONCLUSIVE>,
// hard:<code>, flag:<name>, or layer_p<=<kbf|fc|lineup>:<x> with x a
// decimal in (0, 1].
func parseEvalCriterion(text string) ([]evalEvent, error) {
	if text == "" {
		return nil, errors.New("an evaluation criterion needs at least one event")
	}
	if strings.ContainsFunc(text, unicode.IsSpace) {
		return nil, fmt.Errorf("the evaluation criterion %q contains white space", text)
	}
	var events []evalEvent
	for event := range strings.SplitSeq(text, "|") {
		if rest, ok := strings.CutPrefix(event, evalEventLayerP); ok {
			layer, level, found := strings.Cut(rest, ":")
			x, err := strconv.ParseFloat(level, 64)
			if !found || !slices.Contains(evalPLayers, layer) || err != nil || !(x > 0 && x <= 1) {
				return nil, fmt.Errorf("the criterion event %q needs a layer with a p (%s) and a level in (0, 1]", event, strings.Join(evalPLayers, ", "))
			}
			events = append(events, evalEvent{kind: evalEventLayerP, name: layer, maxP: x})
			continue
		}
		kind, name, _ := strings.Cut(event, ":")
		known := name != "" && (kind == evalEventHard || kind == evalEventFlag || kind == evalEventResult && slices.Contains(evalResults, name))
		if !known {
			return nil, fmt.Errorf("the criterion event %q is not supported", event)
		}
		events = append(events, evalEvent{kind: kind, name: name})
	}
	return events, nil
}

// matchEvalCriterion reports whether an audit record is a detection: any
// event holds over it. A layer_p<= event holds when the layer's p is not
// null and at most x, whatever the layer's role.
func matchEvalCriterion(events []evalEvent, a *auditBody) bool {
	for _, event := range events {
		switch event.kind {
		case evalEventResult:
			if a.Result == event.name {
				return true
			}
		case evalEventHard:
			if slices.Contains(a.HardEvidence, event.name) {
				return true
			}
		case evalEventFlag:
			if slices.ContainsFunc(a.PurityFlags, func(f purityFlag) bool { return f.Flag == event.name }) {
				return true
			}
		case evalEventLayerP:
			if slices.ContainsFunc(a.Layers, func(l auditLayer) bool { return l.Layer == event.name && l.P != nil && *l.P <= event.maxP }) {
				return true
			}
		}
	}
	return false
}

// summarizeEval is the counting rule v2: the runs tagged with the key's
// scenario, by run id; a run with an abort reason is listed, not counted;
// for a key whose aspect names a layer, a run without that layer valid is
// listed as not applicable, not counted; a counted run is a detection when
// the criterion matches it. The p-values are the counted runs' non-null
// p_audit, ascending; the interval is the 95 % Clopper–Pearson interval,
// (0, 1) for no run.
func summarizeEval(key, criterion string, runs []evalBundleRun) (evalBundleScenario, error) {
	scenario, aspect, err := parseEvalKeyParts(key)
	if err != nil {
		return evalBundleScenario{}, err
	}
	events, err := parseEvalCriterion(criterion)
	if err != nil {
		return evalBundleScenario{}, err
	}
	var tagged []*auditBody
	for i := range runs {
		if runs[i].Scenario == scenario {
			tagged = append(tagged, &runs[i].Audit)
		}
	}
	slices.SortFunc(tagged, func(a, b *auditBody) int { return cmp.Compare(a.RunID, b.RunID) })
	s := evalBundleScenario{Key: key, Criterion: criterion, PValues: []float64{}, RunIDs: []int64{}, AbortedRunIDs: []int64{},
		NotApplicableRunIDs: []int64{}}
	layerKey := slices.Contains(evalLayerAspects, aspect)
	for i, a := range tagged {
		if i > 0 && tagged[i-1].RunID == a.RunID {
			return evalBundleScenario{}, fmt.Errorf("evaluation run %d appears twice", a.RunID)
		}
		if a.AbortReason != "" {
			s.AbortedRunIDs = append(s.AbortedRunIDs, a.RunID)
			continue
		}
		if layerKey && !slices.ContainsFunc(a.Layers, func(l auditLayer) bool { return l.Layer == aspect && l.Valid }) {
			s.NotApplicableRunIDs = append(s.NotApplicableRunIDs, a.RunID)
			continue
		}
		s.N++
		s.RunIDs = append(s.RunIDs, a.RunID)
		if matchEvalCriterion(events, a) {
			s.Detections++
		}
		if a.PAudit != nil {
			s.PValues = append(s.PValues, *a.PAudit)
		}
	}
	slices.Sort(s.PValues)
	s.CILo, s.CIHi, _ = clopperPearson95(s.Detections, s.N)
	return s, nil
}

// ---------------------------------------------------------------------------
// Bundle checks (the import checks of the log, re-implemented)
// ---------------------------------------------------------------------------

// checkedBundle is a bundle that passed checkEvalBundle, with what the
// entry checks compare it to.
type checkedBundle struct {
	evalBundle
	dataSHA256 string
	// size and root are the source checkpoint's tree.
	size int64
	root tlog.Hash
	// entries are the embedded source entries by index.
	entries map[int64]*logEntry
	// method is the embedded method entry of the bundle's method version.
	method           *logEntry
	methodDefinition rawJSON
	// baselines are the source baseline entries the runs cite, ascending.
	baselines []int64
}

// scenario returns the bundle's summary of key, or nil.
func (b *checkedBundle) scenario(key string) *evalBundleScenario {
	for i := range b.Scenarios {
		if b.Scenarios[i].Key == key {
			return &b.Scenarios[i]
		}
	}
	return nil
}

// ref is the bundle reference its eval entries carry.
func (b *checkedBundle) ref() evalBundleRef {
	return evalBundleRef{
		SourceOrigin:             b.Source.Origin,
		SourceVKey:               b.Source.VKey,
		SourceCheckpointSize:     b.size,
		SourceCheckpointRoot:     hex.EncodeToString(b.root[:]),
		SourceMethodVersion:      b.MethodVersion,
		SourceMethodLogIndex:     b.method.Index,
		SourceBaselineLogIndexes: b.baselines,
	}
}

// checkEvalBundle checks a bundle file as the log's import does, offline:
// its form, its source log, its criteria, its runs, its manifest and its
// summaries. now is the current Unix time.
func checkEvalBundle(file []byte, now int64) (*checkedBundle, error) {
	bundle, err := checkEvalBundleForm(file)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(file)
	b := &checkedBundle{evalBundle: *bundle, dataSHA256: hex.EncodeToString(sum[:])}
	if err := b.checkSource(); err != nil {
		return nil, fmt.Errorf("source log: %w", err)
	}
	evaluation, err := b.checkCriteria()
	if err != nil {
		return nil, fmt.Errorf("criteria: %w", err)
	}
	if err := b.checkRuns(evaluation, now); err != nil {
		return nil, fmt.Errorf("runs: %w", err)
	}
	if err := b.checkManifest(); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := b.checkSummaries(); err != nil {
		return nil, fmt.Errorf("summaries: %w", err)
	}
	return b, nil
}

// checkEvalBundleForm decodes the file: canonical JSON of the bundle
// format, with no member the format does not define and every member it
// defines, so that one bundle has one byte form and one hash.
func checkEvalBundleForm(file []byte) (*evalBundle, error) {
	if !isCanonical(file) {
		return nil, errors.New("the bundle is not canonical JSON")
	}
	var bundle evalBundle
	if err := decodeJSONStrict(file, &bundle); err != nil {
		return nil, fmt.Errorf("the bundle does not decode as %s: %w", evalBundleSchemaV2, err)
	}
	again, err := canonicalJSON(bundle)
	if err != nil || !bytes.Equal(again, file) {
		return nil, fmt.Errorf("the bundle is not in the %s form: a member is missing or has a form the format does not give it", evalBundleSchemaV2)
	}
	if bundle.Schema != evalBundleSchemaV2 {
		return nil, fmt.Errorf("the bundle has schema %q, not %s", bundle.Schema, evalBundleSchemaV2)
	}
	if bundle.Environment != evalEnvironmentLab {
		return nil, fmt.Errorf("the bundle comes from the %q environment, not lab", bundle.Environment)
	}
	return &bundle, nil
}

// checkSource opens the source checkpoint with the bundle's verifier key,
// whose name must be the source origin, and checks every embedded entry:
// strictly ascending indexes inside the tree, canonical fp-log/v1 bytes and
// an inclusion proof under the checkpoint's root.
func (b *checkedBundle) checkSource() error {
	src := b.Source
	verifier, err := note.NewVerifier(src.VKey)
	if err != nil {
		return fmt.Errorf("the verifier key %q is malformed: %w", src.VKey, err)
	}
	if verifier.Name() != src.Origin {
		return fmt.Errorf("the verifier key names %s, not the origin %s", verifier.Name(), src.Origin)
	}
	n, err := note.Open([]byte(src.Checkpoint), note.VerifierList(verifier))
	if err != nil {
		return fmt.Errorf("the checkpoint is not signed by %s", src.VKey)
	}
	lines := strings.Split(n.Text, "\n")
	if len(lines) != 4 || lines[0] != src.Origin || lines[3] != "" {
		return fmt.Errorf("the checkpoint is not a checkpoint of %s", src.Origin)
	}
	size, err := strconv.ParseInt(lines[1], 10, 64)
	root, rootErr := base64.StdEncoding.DecodeString(lines[2])
	if err != nil || size < 1 || strconv.FormatInt(size, 10) != lines[1] || rootErr != nil || len(root) != tlog.HashSize {
		return errors.New("the checkpoint's size or root is malformed")
	}
	b.size = size
	copy(b.root[:], root)
	b.entries = map[int64]*logEntry{}
	previous := int64(-1)
	for _, embedded := range src.Entries {
		if embedded.Index <= previous || embedded.Index >= size {
			return fmt.Errorf("entry %d is out of order or outside the tree of size %d", embedded.Index, size)
		}
		previous = embedded.Index
		text := []byte(embedded.CanonicalJSON)
		if !isCanonical(text) {
			return fmt.Errorf("entry %d is not canonical JSON", embedded.Index)
		}
		e, err := parseEnvelope(embedded.Index, text, tlog.RecordHash(text))
		if err != nil {
			return err
		}
		proof, err := parseHashes(embedded.Proof)
		if err != nil {
			return fmt.Errorf("the inclusion proof of entry %d is malformed: %w", embedded.Index, err)
		}
		if err := tlog.CheckRecord(tlog.RecordProof(proof), size, b.root, e.Index, e.Leaf); err != nil {
			return fmt.Errorf("entry %d is not in the tree of size %d: %w", e.Index, size, err)
		}
		b.entries[e.Index] = e
	}
	return nil
}

// checkCriteria finds the one embedded method entry of the bundle's method
// version and checks that its audit.evaluation has exactly the bundle's
// keys, in order, each with the bundle's criterion, all parsable. It
// returns the evaluation criteria.
func (b *checkedBundle) checkCriteria() (map[string]string, error) {
	for _, index := range slices.Sorted(maps.Keys(b.entries)) {
		e := b.entries[index]
		if e.Type != typeMethod {
			continue
		}
		var m methodBody
		if err := e.body(&m); err != nil {
			return nil, err
		}
		if m.Version != b.MethodVersion {
			continue
		}
		if b.method != nil {
			return nil, fmt.Errorf("entries %d and %d are both method %s", b.method.Index, e.Index, m.Version)
		}
		if err := checkMethodEntry(e); err != nil {
			return nil, err
		}
		b.method, b.methodDefinition = e, m.Definition
	}
	if b.method == nil {
		return nil, fmt.Errorf("no embedded entry is method %s", b.MethodVersion)
	}
	var definition methodDefinition
	if err := decodeJSON(b.methodDefinition, &definition); err != nil {
		return nil, fmt.Errorf("the definition of method %s does not decode: %w", b.MethodVersion, err)
	}
	if definition.Suite.Audit == nil || len(definition.Suite.Audit.Evaluation) == 0 {
		return nil, fmt.Errorf("method %s states no evaluation criteria", b.MethodVersion)
	}
	evaluation := definition.Suite.Audit.Evaluation
	keys := slices.Sorted(maps.Keys(evaluation))
	got := make([]string, len(b.Scenarios))
	for i, s := range b.Scenarios {
		got[i] = s.Key
	}
	if !slices.Equal(got, keys) {
		return nil, fmt.Errorf("the bundle summarizes the keys %v; method %s states %v", got, b.MethodVersion, keys)
	}
	for _, s := range b.Scenarios {
		if s.Criterion != evaluation[s.Key] {
			return nil, fmt.Errorf("the bundle states the criterion %q for %s; method %s states %q", s.Criterion, s.Key, b.MethodVersion, evaluation[s.Key])
		}
		if _, err := parseEvalKey(s.Key); err != nil {
			return nil, err
		}
		if _, err := parseEvalCriterion(s.Criterion); err != nil {
			return nil, fmt.Errorf("key %s: %w", s.Key, err)
		}
	}
	return evaluation, nil
}

// checkRuns checks the run rules: run ids and unsent run ids strictly
// ascending, positive and disjoint, at least one of either; each run a lab
// e2e evaluation run of the bundle's model under the embedded method entry,
// tagged with a scenario a key counts, that sent a probe; it cites an
// embedded baseline entry of the model and, per batch, an embedded
// batch_commit entry of that batch and layer; the method entry
// (pre-registration) and every cited commit (committed before use) are no
// later than its start; it finished by the bundle's time, which is not in
// the future. It records the cited baseline entries.
func (b *checkedBundle) checkRuns(evaluation map[string]string, now int64) error {
	if len(b.Runs)+len(b.UnsentRunIDs) == 0 {
		return errors.New("the bundle holds no run")
	}
	if b.CreatedAt > now {
		return fmt.Errorf("the bundle was created at %s, in the future", utc(b.CreatedAt))
	}
	covered := map[string]bool{}
	for key := range evaluation {
		if scenario, err := parseEvalKey(key); err == nil {
			covered[scenario] = true
		}
	}
	sent := map[int64]bool{}
	previous := int64(0)
	b.baselines = []int64{}
	for _, r := range b.Runs {
		a := &r.Audit
		if a.RunID <= previous {
			return fmt.Errorf("run %d is out of order", a.RunID)
		}
		previous = a.RunID
		sent[a.RunID] = true
		if err := b.checkRun(r.Scenario, a, covered); err != nil {
			return fmt.Errorf("run %d: %w", a.RunID, err)
		}
		if !slices.Contains(b.baselines, a.BaselineLogIndex) {
			b.baselines = append(b.baselines, a.BaselineLogIndex)
		}
	}
	previous = 0
	for _, id := range b.UnsentRunIDs {
		if id <= previous || sent[id] {
			return fmt.Errorf("unsent run %d is out of order or also a run that sent probes", id)
		}
		previous = id
	}
	slices.Sort(b.baselines)
	return nil
}

// checkRun checks one run of the bundle (checkRuns).
func (b *checkedBundle) checkRun(scenario string, a *auditBody, covered map[string]bool) error {
	switch {
	case a.Model != b.Model:
		return fmt.Errorf("the run audits %s, not %s", a.Model, b.Model)
	case a.MethodVersion != b.MethodVersion || a.MethodLogIndex != b.method.Index:
		return fmt.Errorf("the run cites method %s at entry %d, not %s at entry %d", a.MethodVersion, a.MethodLogIndex, b.MethodVersion, b.method.Index)
	case a.NetworkPolicy != policyLab || a.Kind != auditKindE2E || a.TriggerKind != triggerKindEval:
		return fmt.Errorf("the run is a %s %s run triggered by %q, not a lab e2e evaluation run", a.NetworkPolicy, a.Kind, a.TriggerKind)
	case a.ProbesSent <= 0:
		return errors.New("the run sent no probe")
	case scenario == "" || !covered[scenario]:
		return fmt.Errorf("no evaluation key counts the scenario %q", scenario)
	case b.method.Time > a.StartedAt:
		return fmt.Errorf("the run started at %s, before method %s was logged at %s", utc(a.StartedAt), b.MethodVersion, utc(b.method.Time))
	case a.FinishedAt > b.CreatedAt:
		return fmt.Errorf("the run finished at %s, after the bundle was created", utc(a.FinishedAt))
	case a.Fillers == nil || *a.Fillers < 0:
		return errors.New("the run states no filler count")
	case (*a.Fillers > 0) != (evalScenarioBase(scenario) == evalScenarioProbeAware):
		return fmt.Errorf("the run of scenario %q sent %d fillers; only probe_aware runs send fillers, and they always do", scenario, *a.Fillers)
	}
	baseline, ok := b.entries[a.BaselineLogIndex]
	if !ok || baseline.Type != typeBaseline {
		return fmt.Errorf("the run cites baseline entry %d, which the bundle does not hold", a.BaselineLogIndex)
	}
	var body baselineBody
	if err := baseline.body(&body); err != nil {
		return err
	}
	if body.Model != b.Model {
		return fmt.Errorf("the run cites baseline entry %d of %s", a.BaselineLogIndex, body.Model)
	}
	for _, ref := range a.Batches {
		commit, ok := b.entries[ref.CommitLogIndex]
		if !ok || commit.Type != typeBatchCommit {
			return fmt.Errorf("the run cites batch_commit entry %d, which the bundle does not hold", ref.CommitLogIndex)
		}
		var c batchCommitBody
		if err := commit.body(&c); err != nil {
			return err
		}
		if c.BatchID != ref.BatchID || c.Layer != ref.Layer {
			return fmt.Errorf("the run cites batch %s (%s) at entry %d, which commits batch %s (%s)", ref.BatchID, ref.Layer, ref.CommitLogIndex, c.BatchID, c.Layer)
		}
		if commit.Time > a.StartedAt {
			return fmt.Errorf("the run started at %s, before batch %s was committed at %s", utc(a.StartedAt), ref.BatchID, utc(commit.Time))
		}
	}
	return nil
}

// checkManifest checks the bundle's scenario manifest: canonical JSON of an
// object of schema fp-eval-manifest/v1, whose SHA-256 an embedded
// annotation of the bundle's method entry registers ("eval_manifest
// sha256:<hex>"), logged no later than the start of every run.
func (b *checkedBundle) checkManifest() error {
	text := []byte(b.Manifest)
	var head struct {
		Schema string `json:"schema"`
	}
	if !isCanonical(text) || decodeJSON(text, &head) != nil || head.Schema != evalManifestSchemaV1 {
		return fmt.Errorf("the manifest is not canonical JSON of schema %s", evalManifestSchemaV1)
	}
	sum := sha256.Sum256(text)
	note := evalManifestNotePrefix + hex.EncodeToString(sum[:])
	for _, index := range slices.Sorted(maps.Keys(b.entries)) {
		e := b.entries[index]
		if e.Type != typeAnnotation {
			continue
		}
		var a annotationBody
		if err := e.body(&a); err != nil {
			return err
		}
		if a.TargetLogIndex != b.method.Index || a.Note != note {
			continue
		}
		for _, r := range b.Runs {
			if e.Time > r.Audit.StartedAt {
				return fmt.Errorf("annotation %d registers the manifest at %s, after run %d started at %s", e.Index, utc(e.Time), r.Audit.RunID, utc(r.Audit.StartedAt))
			}
		}
		return nil
	}
	return fmt.Errorf("no embedded annotation of method entry %d registers the manifest (%s)", b.method.Index, note)
}

// checkSummaries recounts every key with fpverify's own counting rule and
// Clopper–Pearson: the counts, run ids and p-values must be the bundle's
// exactly, the interval within 1e-9.
func (b *checkedBundle) checkSummaries() error {
	for _, s := range b.Scenarios {
		want, err := summarizeEval(s.Key, s.Criterion, b.Runs)
		if err != nil {
			return fmt.Errorf("key %s: %w", s.Key, err)
		}
		switch {
		case s.N != want.N || s.Detections != want.Detections:
			return fmt.Errorf("key %s states %d detections in %d runs; the runs give %d in %d", s.Key, s.Detections, s.N, want.Detections, want.N)
		case !slices.Equal(s.RunIDs, want.RunIDs) || !slices.Equal(s.AbortedRunIDs, want.AbortedRunIDs):
			return fmt.Errorf("key %s counts the runs %v and lists %v as aborted; the runs give %v and %v", s.Key, s.RunIDs, s.AbortedRunIDs, want.RunIDs, want.AbortedRunIDs)
		case !slices.Equal(s.NotApplicableRunIDs, want.NotApplicableRunIDs):
			return fmt.Errorf("key %s lists the runs %v as not applicable; the runs give %v", s.Key, s.NotApplicableRunIDs, want.NotApplicableRunIDs)
		case !slices.Equal(s.PValues, want.PValues):
			return fmt.Errorf("key %s states the p-values %v; the runs give %v", s.Key, s.PValues, want.PValues)
		case math.Abs(s.CILo-want.CILo) > cpTolerance || math.Abs(s.CIHi-want.CIHi) > cpTolerance:
			return fmt.Errorf("key %s states the interval (%v, %v); the 95%% Clopper–Pearson interval of %d in %d is (%v, %v)",
				s.Key, s.CILo, s.CIHi, want.Detections, want.N, want.CILo, want.CIHi)
		}
	}
	return nil
}

// methodDefinitionWithoutVersion is the canonical form of a method
// definition without its version member: the method under any name.
func methodDefinitionWithoutVersion(definition rawJSON) ([]byte, error) {
	var members map[string]rawJSON
	if err := decodeJSON(definition, &members); err != nil {
		return nil, err
	}
	if members == nil {
		return nil, errors.New("a method definition is an object")
	}
	delete(members, "version")
	return canonicalJSON(members)
}

// readEvalBundle reads a bundle file of at most evalBundleMaxBytes.
func readEvalBundle(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, evalBundleMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > evalBundleMaxBytes {
		return nil, fmt.Errorf("the bundle %s is larger than 16 MiB, the largest a log imports", path)
	}
	return data, nil
}

// ---------------------------------------------------------------------------
// verify-eval
// ---------------------------------------------------------------------------

// verifyEval is verify-eval after the trust steps: the eval entry at index,
// included in the verified tree, names the bundle file by its SHA-256; the
// bundle passes the import checks; the entry logs one of its keys as the
// bundle summarizes it, under the evaluated method; and the source log is
// tied to this log (same origin) or reported as the importer's statement
// (another origin). With all, every entry logged for the bundle is checked
// and the entries must log each key once.
func (v *verifier) verifyEval(ctx context.Context, index int64, file []byte, all bool) {
	sum := sha256.Sum256(file)
	dataSHA256 := hex.EncodeToString(sum[:])
	check := "entry " + itoa(index)
	e, err := v.fetchEntry(ctx, index)
	if err != nil {
		v.rep.record(check, err)
		return
	}
	v.rep.Entry = rawJSON(e.Canonical)
	v.rep.ok(check, "a canonical %s entry with leaf hash %s, included in the tree of size %d", e.Type, hex.EncodeToString(e.Leaf[:]), v.cp.Size)
	body, err := evalEntryOf(e)
	if err != nil {
		v.rep.fail(check, "%s", err.Error())
		return
	}
	if body.DataSHA256 != dataSHA256 {
		v.rep.fail("bundle file", "entry %d names the bundle %s; the file's SHA-256 is %s", index, body.DataSHA256, dataSHA256)
		return
	}
	b, err := checkEvalBundle(file, v.deps.now().Unix())
	if err != nil {
		v.rep.fail("bundle file", "%s", err.Error())
		return
	}
	v.rep.ok("bundle file", "%s, the bundle entry %d names: %s of %s under method %s (entry %d of %s), %d runs that sent probes and %d that sent none, %d keys; its %d source entries are in the signed tree of size %d, its runs follow the rules and every key's summary is the recount",
		dataSHA256, index, evalBundleSchemaV2, b.Model, b.MethodVersion, b.method.Index, b.Source.Origin, len(b.Runs), len(b.UnsentRunIDs), len(b.Scenarios), len(b.entries), b.size)

	v.checkEvalSource(ctx, b)
	key, err := v.checkBundleEntry(ctx, e, b)
	if err != nil {
		v.rep.record(check+" against the bundle", err)
	} else {
		v.reportBundleEntry(check, key, b)
	}
	if all {
		v.checkBundleEntries(ctx, index, key, b)
	}
}

// evalEntryOf returns the body of an end-to-end evaluation entry.
func evalEntryOf(e *logEntry) (*evalBody, error) {
	if e.Type != typeEval {
		return nil, fmt.Errorf("entry %d is a %s entry, not an eval entry", e.Index, e.Type)
	}
	var body evalBody
	if err := e.body(&body); err != nil {
		return nil, err
	}
	if body.Source != evalSourceE2E {
		return nil, fmt.Errorf("eval entry %d is a %s evaluation, not an end-to-end evaluation with a bundle", e.Index, body.Source)
	}
	return &body, nil
}

// checkEvalSource ties the bundle's source log to this log. Same origin:
// the bundle's key is a log key trusted at the source checkpoint's size,
// and the verified tree extends the source tree, so every embedded entry
// is part of this log. Another origin: the trust in its key is the
// importing operator's statement.
func (v *verifier) checkEvalSource(ctx context.Context, b *checkedBundle) {
	src := b.Source
	if src.Origin != v.origin {
		v.rep.warn("source log", "source log %s, key %s: trust is the importing operator's statement; verify that log with verify-log", src.Origin, src.VKey)
		return
	}
	if !slices.Contains(keysAt(v.state.LogKeys, b.size), src.VKey) {
		v.rep.fail("source log", "the bundle's key %s is not a log key trusted at size %d", src.VKey, b.size)
		return
	}
	if err := v.consistent(ctx, b.size, b.root, v.cp.Size, v.cp.Root); err != nil {
		v.rep.record("source log", err)
		return
	}
	v.rep.ok("source log", "this log: the source checkpoint of size %d is signed by a log key trusted at that size and the verified tree of size %d extends it, so the %d embedded entries are entries of this log",
		b.size, v.cp.Size, len(b.entries))
}

// checkBundleEntry checks one end-to-end evaluation entry against the
// checked bundle and returns the key it logs: the entry names the bundle;
// its own rules hold and it cites a method entry of its version whose
// criterion for the key is the entry's; it states the key's criterion,
// counts, p-values, interval (within 1e-9) and aborted runs as the bundle
// does, and the bundle's source; its method entry holds the evaluated
// definition under any version (the source method entry itself for this
// log's own bundle); and a baseline it cites holds the data of the one
// source baseline the runs used, which it must cite for this log's own
// bundle (checkTargetBaseline).
func (v *verifier) checkBundleEntry(ctx context.Context, e *logEntry, b *checkedBundle) (string, error) {
	lookup := func(i int64) (*logEntry, error) { return v.fetchEntry(ctx, i) }
	body, err := evalEntryOf(e)
	if err != nil {
		return "", err
	}
	if body.DataSHA256 != b.dataSHA256 {
		return "", fmt.Errorf("entry %d names the bundle %s, not %s", e.Index, body.DataSHA256, b.dataSHA256)
	}
	if err := checkEvalEntry(e, lookup); err != nil {
		return "", err
	}
	s := b.scenario(body.Scenario)
	switch {
	case s == nil:
		return "", fmt.Errorf("entry %d logs the key %q, which the bundle does not summarize", e.Index, body.Scenario)
	case body.Model != b.Model:
		return "", fmt.Errorf("entry %d is an evaluation of %s; the bundle evaluates %s", e.Index, body.Model, b.Model)
	case body.Criterion != s.Criterion:
		return "", fmt.Errorf("entry %d states the criterion %q for %s; the bundle states %q", e.Index, body.Criterion, s.Key, s.Criterion)
	case body.N != s.N || body.Detections != s.Detections:
		return "", fmt.Errorf("entry %d states %d detections in %d runs for %s; the bundle gives %d in %d", e.Index, body.Detections, body.N, s.Key, s.Detections, s.N)
	case !slices.Equal(body.PValues, s.PValues):
		return "", fmt.Errorf("entry %d states the p-values %v for %s; the bundle gives %v", e.Index, body.PValues, s.Key, s.PValues)
	case math.Abs(body.CILo-s.CILo) > cpTolerance || math.Abs(body.CIHi-s.CIHi) > cpTolerance:
		return "", fmt.Errorf("entry %d states the interval (%v, %v) for %s; the bundle gives (%v, %v)", e.Index, body.CILo, body.CIHi, s.Key, s.CILo, s.CIHi)
	case body.Aborted != len(s.AbortedRunIDs):
		return "", fmt.Errorf("entry %d states %d aborted runs for %s; the bundle lists %d", e.Index, body.Aborted, s.Key, len(s.AbortedRunIDs))
	case body.NotApplicable != len(s.NotApplicableRunIDs):
		return "", fmt.Errorf("entry %d states %d not applicable runs for %s; the bundle lists %d", e.Index, body.NotApplicable, s.Key, len(s.NotApplicableRunIDs))
	}
	if want := b.ref(); body.Bundle.SourceOrigin != want.SourceOrigin || body.Bundle.SourceVKey != want.SourceVKey ||
		body.Bundle.SourceCheckpointSize != want.SourceCheckpointSize || body.Bundle.SourceCheckpointRoot != want.SourceCheckpointRoot ||
		body.Bundle.SourceMethodVersion != want.SourceMethodVersion || body.Bundle.SourceMethodLogIndex != want.SourceMethodLogIndex ||
		!slices.Equal(body.Bundle.SourceBaselineLogIndexes, want.SourceBaselineLogIndexes) {
		got, _ := encodeJSON(body.Bundle)
		wanted, _ := encodeJSON(want)
		return "", fmt.Errorf("entry %d states the bundle source %s; the bundle's is %s", e.Index, got, wanted)
	}

	method, err := lookup(body.MethodLogIndex)
	if err != nil {
		return "", err
	}
	if err := checkMethodEntry(method); err != nil {
		return "", err
	}
	if b.Source.Origin == v.origin && (body.MethodLogIndex != b.method.Index || body.MethodVersion != b.MethodVersion) {
		return "", fmt.Errorf("entry %d cites method %s at entry %d; this log's own bundle was evaluated under method %s at entry %d",
			e.Index, body.MethodVersion, body.MethodLogIndex, b.MethodVersion, b.method.Index)
	}
	var m methodBody
	if err := method.body(&m); err != nil {
		return "", err
	}
	got, err := methodDefinitionWithoutVersion(m.Definition)
	if err != nil {
		return "", fmt.Errorf("method entry %d: the definition does not decode: %w", method.Index, err)
	}
	want, err := methodDefinitionWithoutVersion(b.methodDefinition)
	if err != nil {
		return "", fmt.Errorf("the bundle's method definition does not decode: %w", err)
	}
	if !bytes.Equal(got, want) {
		return "", fmt.Errorf("entry %d cites method entry %d, whose definition is not the evaluated method %s's", e.Index, method.Index, b.MethodVersion)
	}

	if err := b.checkTargetBaseline(e.Index, body.BaselineLogIndex, b.Source.Origin == v.origin, lookup); err != nil {
		return "", err
	}
	return body.Scenario, nil
}

// checkTargetBaseline checks the baseline entry index an evaluation entry
// cites in this log: an earlier baseline entry of the bundle's model with
// the data of the one source baseline entry every run cites. It may cite
// none (-1) unless the bundle is this log's own (sameOrigin) and its runs
// cite one source baseline with data: that entry is in this log, so the
// import always finds a baseline to cite.
func (b *checkedBundle) checkTargetBaseline(entryIndex, index int64, sameOrigin bool, lookup entryLookup) error {
	if index == -1 {
		if !sameOrigin || len(b.baselines) != 1 {
			return nil
		}
		var source baselineBody
		if err := b.entries[b.baselines[0]].body(&source); err != nil {
			return err
		}
		if source.DataSHA256 == "" {
			return nil
		}
		return fmt.Errorf("entry %d cites no baseline entry; this log's own bundle was evaluated against source baseline entry %d, which is in this log", entryIndex, b.baselines[0])
	}
	if len(b.baselines) != 1 {
		return fmt.Errorf("entry %d cites baseline entry %d, but the bundle's runs cite %d source baselines, not one", entryIndex, index, len(b.baselines))
	}
	cited, err := citedEntry(lookup, index, entryIndex, typeBaseline, "baseline entry")
	if err != nil {
		return err
	}
	var here, source baselineBody
	if err := cited.body(&here); err != nil {
		return err
	}
	if err := b.entries[b.baselines[0]].body(&source); err != nil {
		return err
	}
	if here.Model != b.Model || source.DataSHA256 == "" || here.DataSHA256 != source.DataSHA256 {
		return fmt.Errorf("entry %d cites baseline entry %d, which does not hold the data of source baseline entry %d", entryIndex, index, b.baselines[0])
	}
	return nil
}

// reportBundleEntry reports an entry that checked out against the bundle.
func (v *verifier) reportBundleEntry(check, key string, b *checkedBundle) {
	s := b.scenario(key)
	v.rep.ok(check+" against the bundle", "logs key %s (%s): %d detections in %d runs, %d aborted, as the bundle's recount; the method entry it cites holds the evaluated definition",
		key, s.Criterion, s.Detections, s.N, len(s.AbortedRunIDs))
}

// checkBundleEntries is --all: every entry logged for the bundle, by its
// subject, checks out against it, and they log each key of the bundle
// once. The entry at first, already checked, logs firstKey ("" when it
// failed).
func (v *verifier) checkBundleEntries(ctx context.Context, first int64, firstKey string, b *checkedBundle) {
	subject := evalBundleSubjectPrefix + b.dataSHA256
	var indexes []int64
	err := v.listViews(ctx, 0, v.cp.Size, typeEval, subject, func(view entryView) error {
		indexes = append(indexes, view.Index)
		return nil
	})
	if err != nil {
		v.rep.record("bundle entries", err)
		return
	}
	if !slices.Contains(indexes, first) {
		v.rep.fail("bundle entries", "the log lists the entries %v for %s, without entry %d", indexes, subject, first)
		return
	}
	logged := map[string][]int64{}
	failed := firstKey == ""
	for _, index := range indexes {
		key := firstKey
		if index != first {
			check := "entry " + itoa(index)
			e, err := v.fetchEntry(ctx, index)
			if err != nil {
				v.rep.record(check, err)
				failed = true
				continue
			}
			if key, err = v.checkBundleEntry(ctx, e, b); err != nil {
				v.rep.record(check+" against the bundle", err)
				failed = true
				continue
			}
			v.reportBundleEntry(check, key, b)
		}
		logged[key] = append(logged[key], index)
	}
	if failed {
		return
	}
	var problems []string
	for _, s := range b.Scenarios {
		switch entries := logged[s.Key]; len(entries) {
		case 1:
		case 0:
			problems = append(problems, fmt.Sprintf("no entry logs key %s", s.Key))
		default:
			problems = append(problems, fmt.Sprintf("entries %v all log key %s", entries, s.Key))
		}
	}
	if len(problems) > 0 {
		v.rep.fail("bundle entries", "%s", strings.Join(problems, "; "))
		return
	}
	v.rep.ok("bundle entries", "the %d entries %v listed for %s log each of the bundle's %d keys once", len(indexes), indexes, subject, len(b.Scenarios))
}
