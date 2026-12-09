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
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"

	"golang.org/x/mod/sumdb/note"
	"golang.org/x/mod/sumdb/tlog"
	"gorm.io/gorm"
)

// Evaluation keys and the fp-eval-criterion/v1 grammar are the contract the
// spec §13.1 evaluations are verified by: the method registers one
// criterion per key (AuditSuite.Evaluation) before any lab run, and the
// lab bundle, its import and fpverify count detections with the same rules.

// Sources of an evaluation result (fp_eval_results.Detail.source and the
// eval log entry's source): the simulated audits of a calibration report,
// or the end-to-end scenarios of spec §13.1 run in a lab and imported.
const (
	EvalSourceCalibration   = "calibration"
	EvalSourceE2EEvaluation = "e2e_evaluation"
)

// evalScenarioHonest is the honest control; its aspect keys honest/l1,
// honest/l0 and honest/lineup are the evidence basis of a hard or scored
// end-to-end layer mode (AuditSuite). evalScenarioProbeAware is the only
// scenario whose runs carry fillers.
const (
	evalScenarioHonest     = "honest"
	evalScenarioProbeAware = "probe_aware"
)

// evalScenarioBase is the base name of a run's scenario tag: its part
// before the first "-".
func evalScenarioBase(scenario string) string {
	base, _, _ := strings.Cut(scenario, "-")
	return base
}

// evalLayerAspects are the aspects that name a layer: a key with one counts
// only the runs whose audit entry has that layer valid.
var evalLayerAspects = []string{LayerL1, LayerL0, LayerLineup, LayerKBF, LayerFC}

// evalKeyMaxBytes is the length of fp_eval_results.scenario.
const evalKeyMaxBytes = 64

// EvalScenarioBaseNames are the scenarios of spec §13.1 an evaluation key of
// the method may name, mixing at ε 0.1, 0.3 and 0.5 as three. A lab run's
// scenario is a base name, optionally followed by "-" and a label.
var EvalScenarioBaseNames = []string{
	evalScenarioHonest,
	"substitute_cross_family", "substitute_downgrade", "substitute_adjacent",
	"hidden_prompt", "fake_usage",
	"mix_0.1", "mix_0.3", "mix_0.5", "mix_sticky",
	"probe_aware",
}

var (
	evalScenarioPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,47}$`)
	evalAspectPattern   = regexp.MustCompile(`^[a-z0-9_]{1,15}$`)
)

// ParseEvalKey splits an evaluation key "<scenario>" or
// "<scenario>/<aspect>" into its parts. The scenario is the tag of the lab
// runs the key counts; the aspect names one criterion of several over the
// same runs, such as honest/l1. A key is at most 64 bytes.
func ParseEvalKey(key string) (scenario, aspect string, err error) {
	scenario, aspect, hasAspect := strings.Cut(key, "/")
	if len(key) > evalKeyMaxBytes || !evalScenarioPattern.MatchString(scenario) || hasAspect && !evalAspectPattern.MatchString(aspect) {
		return "", "", common.NewMessage("Evaluation scenario {{scenario}} is not valid", map[string]any{"scenario": key})
	}
	return scenario, aspect, nil
}

// parseEvalKeyBase is ParseEvalKey that also requires the scenario's part
// before the first "-" to be one of EvalScenarioBaseNames (dr §26.2).
func parseEvalKeyBase(key string) (scenario, aspect string, err error) {
	scenario, aspect, err = ParseEvalKey(key)
	if err != nil {
		return "", "", err
	}
	if !slices.Contains(EvalScenarioBaseNames, evalScenarioBase(scenario)) {
		return "", "", common.NewMessage("Evaluation scenario {{scenario}} is not valid", map[string]any{"scenario": key})
	}
	return scenario, aspect, nil
}

// evalTriggerRefPrefix starts the trigger_ref of an evaluation run, which
// ends with the run's scenario (dt §3.10.5 item 1).
const evalTriggerRefPrefix = "eval:"

// evalKeysCover reports whether evaluation has a key whose scenario part is
// scenario: a lab run tagged scenario may start under the method, and its
// bundle counts it under every such key.
func evalKeysCover(evaluation map[string]string, scenario string) bool {
	if scenario == "" {
		return false
	}
	for key := range evaluation {
		if keyScenario, _, err := ParseEvalKey(key); err == nil && keyScenario == scenario {
			return true
		}
	}
	return false
}

// Events of the fp-eval-criterion/v1 grammar.
const (
	EvalEventResult = "result"    // result:<R>, the audit result is R
	EvalEventHard   = "hard"      // hard:<code>, code is among the hard evidence
	EvalEventFlag   = "flag"      // flag:<name>, the audit carries the purity flag
	EvalEventLayerP = "layer_p<=" // layer_p<=<layer>:<x>, the layer's p is at most x
)

// evalPLayers are the layers a layer_p<= event may name: the layers whose
// audit log entry carries a p (an advisory LINEUP included). L1 and L0 give
// an outcome, never a p, so an event on them, or on a misspelt layer, could
// never hold and would make every run count as no detection. Matching a
// criterion at the bundle import and in fpverify must use the same set.
var evalPLayers = []string{LayerKBF, LayerFC, LayerLineup}

// EvalCriterion is a parsed fp-eval-criterion/v1 text: a counted run is a
// detection when any of its events holds. For an honest scenario the
// events are the false results, so zero false results is zero detections.
type EvalCriterion struct {
	Events []EvalEvent
}

// EvalEvent is one event of a criterion.
type EvalEvent struct {
	Kind string
	// Name is the result, the hard-evidence code, the flag or the layer.
	Name string
	// MaxP is the level x of a layer_p<= event, in (0, 1].
	MaxP float64
}

// ParseEvalCriterion parses an fp-eval-criterion/v1 text: events joined by
// "|", without spaces. An event is result:<R> with R one of REJECT, PASS
// and INCONCLUSIVE, hard:<code>, flag:<name>, or layer_p<=<layer>:<x> with
// layer one of evalPLayers and x a decimal in (0, 1].
func ParseEvalCriterion(text string) (EvalCriterion, error) {
	if text == "" {
		return EvalCriterion{}, errors.New("fingerprint: an evaluation criterion needs at least one event")
	}
	if strings.ContainsFunc(text, unicode.IsSpace) {
		return EvalCriterion{}, fmt.Errorf("fingerprint: evaluation criterion %q contains white space", text)
	}
	var criterion EvalCriterion
	for event := range strings.SplitSeq(text, "|") {
		if rest, ok := strings.CutPrefix(event, EvalEventLayerP); ok {
			layer, level, found := strings.Cut(rest, ":")
			x, err := strconv.ParseFloat(level, 64)
			if !found || !slices.Contains(evalPLayers, layer) || err != nil || !(x > 0 && x <= 1) {
				return EvalCriterion{}, fmt.Errorf("fingerprint: evaluation criterion event %q needs a layer with a p (%s) and a level in (0, 1]", event, strings.Join(evalPLayers, ", "))
			}
			criterion.Events = append(criterion.Events, EvalEvent{Kind: EvalEventLayerP, Name: layer, MaxP: x})
			continue
		}
		kind, name, _ := strings.Cut(event, ":")
		known := name != "" && (kind == EvalEventHard || kind == EvalEventFlag ||
			kind == EvalEventResult && slices.Contains([]string{judge.ResultReject, judge.ResultPass, judge.ResultInconclusive}, name))
		if !known {
			return EvalCriterion{}, fmt.Errorf("fingerprint: evaluation criterion event %q is not supported", event)
		}
		criterion.Events = append(criterion.Events, EvalEvent{Kind: kind, Name: name})
	}
	return criterion, nil
}

// Match reports whether a run's audit record is a detection under c: any
// event holds over it (dt §3.10.2). A layer_p<= event holds only for a
// layer of evalPLayers whose p is not null and at most the event's level,
// whatever the layer's role, so an advisory LINEUP p counts.
func (c EvalCriterion) Match(audit AuditBody) bool {
	for _, event := range c.Events {
		switch event.Kind {
		case EvalEventResult:
			if audit.Result == event.Name {
				return true
			}
		case EvalEventHard:
			if slices.Contains(audit.HardEvidence, event.Name) {
				return true
			}
		case EvalEventFlag:
			if slices.ContainsFunc(audit.PurityFlags, func(f PurityFlag) bool { return f.Flag == event.Name }) {
				return true
			}
		case EvalEventLayerP:
			if !slices.Contains(evalPLayers, event.Name) {
				continue
			}
			for _, layer := range audit.Layers {
				if layer.Layer == event.Name && layer.P != nil && *layer.P <= event.MaxP {
					return true
				}
			}
		}
	}
	return false
}

// EvalBundleSchemaV2 is the schema of a lab evidence bundle (dt §3.10.3):
// v1 with the scenario manifest and the not-applicable runs of a layer
// key. No v1 bundle exists (no method registered a key before v2), and v1
// is refused.
const EvalBundleSchemaV2 = "fp-eval-bundle/v2"

// EvalManifestSchemaV1 is the schema of the scenario manifest the lab
// pre-registers: canonical JSON of an object whose schema member is this.
const EvalManifestSchemaV1 = "fp-eval-manifest/v1"

// evalManifestNotePrefix starts the note of the annotation that registers
// a manifest on its method entry, followed by the manifest's hex SHA-256.
const evalManifestNotePrefix = "eval_manifest sha256:"

// EvalBundleMaxBytes is the largest bundle ImportEvalBundle reads; the
// import route reads at most one byte more (dt §3.10.4).
const EvalBundleMaxBytes = 16 << 20

// evalBundleSubjectPrefix and the bundle's hex SHA-256 are the subject of
// the eval entries of an import.
const evalBundleSubjectPrefix = "bundle:"

// EvalBundle is a lab evidence bundle (dt §3.10.3): one claimed model under
// one method version, with every finished lab evaluation run of that pair,
// the summary of every evaluation key of the method, and the source-log
// entries the runs cite with their inclusion proofs. The file is
// CanonicalJSON(EvalBundle), so its SHA-256 names exactly one bundle. It
// holds no secret: audit records are public by construction, lab runs carry
// no channel label, and batches appear only as their commit entries.
type EvalBundle struct {
	Schema        string `json:"schema"`
	Environment   string `json:"environment"`
	CreatedAt     int64  `json:"created_at"`
	Model         string `json:"model"`
	MethodVersion string `json:"method_version"`
	// Manifest is the exact text of the scenario manifest, whose SHA-256 an
	// annotation of the method entry registered before the first run; the
	// annotation is one of Source.Entries.
	Manifest string `json:"manifest"`
	// Source is the log the runs cite.
	Source EvalBundleSource `json:"source"`
	// Scenarios has one summary per evaluation key of the method, by key;
	// a key without a run has N 0.
	Scenarios []EvalBundleScenario `json:"scenarios"`
	// Runs are the runs that sent a probe, by run id.
	Runs []EvalBundleRun `json:"runs"`
	// UnsentRunIDs are the finished evaluation runs that sent no probe.
	UnsentRunIDs []int64 `json:"unsent_run_ids"`
}

// EvalBundleSource is the source log of a bundle: its origin, the verifier
// key that signed Checkpoint and is listed for its tree size, a stored
// signed checkpoint covering every entry, and the entries the runs cite
// (the method entry, every cited baseline and batch_commit entry) by index.
type EvalBundleSource struct {
	Origin     string            `json:"origin"`
	VKey       string            `json:"vkey"`
	Checkpoint string            `json:"checkpoint"`
	Entries    []EvalBundleEntry `json:"entries"`
}

// EvalBundleEntry is one source-log entry: its exact bytes and its RFC 6962
// inclusion proof (hex hashes) under the bundle's checkpoint.
type EvalBundleEntry struct {
	Index         int64    `json:"index"`
	CanonicalJSON string   `json:"canonical_json"`
	Proof         []string `json:"proof"`
}

// EvalBundleRun is one lab evaluation run: its tag and its audit record as
// BuildAuditBody makes it, citing the source log (RunLogRefs).
type EvalBundleRun struct {
	Scenario string    `json:"scenario"`
	Audit    AuditBody `json:"audit"`
}

// EvalBundleScenario is the summary of one evaluation key
// (SummarizeEvalScenario): the counted runs, the detections among them,
// the two-sided Clopper–Pearson 95% interval, the counted runs' p_audit
// values ascending, and the runs listed but not counted: aborted, or, for a
// key whose aspect names a layer, without that layer valid.
type EvalBundleScenario struct {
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

// EvalBundleSpec selects a bundle: the claimed model and the method version
// of its runs, the stored checkpoint (0 for the latest), the bundle's time
// (0 for now) and the text of its scenario manifest.
type EvalBundleSpec struct {
	Model          string
	MethodVersion  string
	CheckpointSize int64
	CreatedAt      int64
	Manifest       string
}

// EvalImportResult is the answer of an import: the bundle's hash, whether
// this import logged it, and its eval entries, one per key.
type EvalImportResult struct {
	DataSHA256 string            `json:"data_sha256"`
	Created    bool              `json:"created"`
	Entries    []EvalImportEntry `json:"entries"`
}

// EvalImportEntry is one logged key of an imported bundle.
type EvalImportEntry struct {
	Scenario string `json:"scenario"`
	EvalID   int64  `json:"eval_id"`
	LogIndex int64  `json:"log_index"`
}

// Refusals of the bundle export and import. Each names no secret: an
// import refusal says which check failed and, for a run rule, which run.
var (
	errEvalBundleTooLarge   = common.NewMessage("The evaluation bundle is too large")
	errEvalBundleForm       = common.NewMessage("The evaluation bundle is not canonical JSON of schema fp-eval-bundle/v2")
	errEvalManifest         = common.NewMessage("The evaluation bundle's manifest is not registered before its runs")
	errEvalBundleProofs     = common.NewMessage("The evaluation bundle's source log proofs do not verify")
	errEvalBundleSummaries  = common.NewMessage("The evaluation bundle's summaries do not match its runs")
	errEvalBundleIncomplete = common.NewMessage("The evaluation bundle does not match the evaluation runs of this instance")
	errEvalMethodNotLogged  = common.NewMessage("The evaluated method version is not logged here")
	errEvalUnfinished       = common.NewMessage("The evaluation still has unfinished runs")
	errEvalWaitCheckpoint   = common.NewMessage("Wait for the next transparency log checkpoint")
)

func errEvalBundleCriteria(version string) error {
	return common.NewMessage("The evaluation bundle's criteria differ from those of method version {{version}}", map[string]any{"version": version})
}

func errEvalRunRules(id int64) error {
	return common.NewMessage("Evaluation run {{id}} breaks the import rules", map[string]any{"id": id})
}

func errEvalNoRuns(modelKey, version string) error {
	return common.NewMessage("No finished evaluation runs for model {{model}} under method version {{version}}",
		map[string]any{"model": modelKey, "version": version})
}

// BuildEvalBundle exports the lab evidence bundle of spec (dt §3.10.3): it
// refuses while an evaluation run of the model may still join the pair or
// has not finished, without a finished run, when the method version
// registers no criterion or a run's tag has no key, and until a stored
// checkpoint covers every entry the runs cite. Two calls with the same
// spec over the same rows return the same bytes.
func BuildEvalBundle(ctx context.Context, spec EvalBundleSpec) ([]byte, error) {
	bundle, err := buildEvalBundle(ctx, spec)
	if err != nil {
		return nil, err
	}
	return CanonicalJSON(bundle)
}

func buildEvalBundle(ctx context.Context, spec EvalBundleSpec) (EvalBundle, error) {
	if err := ctx.Err(); err != nil {
		return EvalBundle{}, err
	}
	db := model.DB.WithContext(ctx)
	state, err := model.GetFpLogState(db)
	if err != nil {
		return EvalBundle{}, err
	}
	if state == nil {
		return EvalBundle{}, ErrLogNotInitialized
	}
	noRuns := errEvalNoRuns(spec.Model, spec.MethodVersion)
	version, err := model.GetFpMethodVersionTx(db, spec.MethodVersion)
	if err != nil {
		return EvalBundle{}, err
	}
	if version == nil {
		return EvalBundle{}, noRuns
	}
	def, err := LoadMethodDefinition(version)
	if err != nil {
		return EvalBundle{}, err
	}
	var evaluation map[string]string
	if def.Suite.Audit != nil {
		evaluation = def.Suite.Audit.Evaluation
	}
	if len(evaluation) == 0 {
		return EvalBundle{}, common.NewMessage("Method version {{version}} registers no evaluation criteria", map[string]any{"version": spec.MethodVersion})
	}
	// A run passes gate 0 only under a logged method, so without the method
	// entry there is no run.
	method, err := model.GetLatestFpLogEntry(db, model.FpLogEntryFilter{Type: string(LogEntryMethod), Subject: "method:" + spec.MethodVersion}, 0)
	if err != nil {
		return EvalBundle{}, err
	}
	if method == nil {
		return EvalBundle{}, noRuns
	}
	// A pending evaluation run takes its method version when it starts, so
	// it may still join the pair.
	active, err := model.ListActiveFpRunsOfModelTx(db, spec.Model, []string{model.FpRunKindE2E})
	if err != nil {
		return EvalBundle{}, err
	}
	for _, r := range active {
		if r.TriggerKind == model.FpTriggerEval && (r.Status == model.FpRunStatusPending || r.MethodVersion == spec.MethodVersion) {
			return EvalBundle{}, errEvalUnfinished
		}
	}
	runs, err := model.ListFpEvalRuns(spec.Model, spec.MethodVersion)
	if err != nil {
		return EvalBundle{}, err
	}
	runs = slices.DeleteFunc(runs, func(r model.FpRun) bool { return r.MethodVersion != spec.MethodVersion })
	if len(runs) == 0 {
		return EvalBundle{}, noRuns
	}

	manifest, err := evalManifestAnnotation(db, spec.Manifest, method.LogIndex)
	if err != nil {
		return EvalBundle{}, err
	}
	bundle := EvalBundle{
		Schema:        EvalBundleSchemaV2,
		Environment:   EvalEnvironmentLab,
		CreatedAt:     spec.CreatedAt,
		Model:         spec.Model,
		MethodVersion: spec.MethodVersion,
		Manifest:      spec.Manifest,
		Source:        EvalBundleSource{Origin: state.Origin, Entries: []EvalBundleEntry{}},
		Scenarios:     []EvalBundleScenario{},
		Runs:          []EvalBundleRun{},
		UnsentRunIDs:  []int64{},
	}
	if bundle.CreatedAt == 0 {
		bundle.CreatedAt = CurrentDeps().Now().Unix()
	}
	cited := map[int64]bool{method.LogIndex: true, manifest.index: true}
	for i := range runs {
		run := &runs[i]
		if !finished(run) || finalizable(run) {
			return EvalBundle{}, errEvalUnfinished
		}
		scenario, ok := strings.CutPrefix(run.TriggerRef, evalTriggerRefPrefix)
		if !ok || !evalKeysCover(evaluation, scenario) {
			return EvalBundle{}, errEvalRunRules(run.Id)
		}
		if run.ProbesSent == 0 {
			bundle.UnsentRunIDs = append(bundle.UnsentRunIDs, run.Id)
			continue
		}
		audit, err := evalRunAudit(db, run)
		if err != nil {
			return EvalBundle{}, err
		}
		if manifest.time > audit.StartedAt {
			return EvalBundle{}, errEvalManifest
		}
		cited[audit.MethodLogIndex], cited[audit.BaselineLogIndex] = true, true
		for _, b := range audit.Batches {
			cited[b.CommitLogIndex] = true
		}
		bundle.Runs = append(bundle.Runs, EvalBundleRun{Scenario: scenario, Audit: audit})
	}
	for _, key := range slices.Sorted(maps.Keys(evaluation)) {
		summary, err := SummarizeEvalScenario(key, evaluation[key], bundle.Runs)
		if err != nil {
			return EvalBundle{}, err
		}
		bundle.Scenarios = append(bundle.Scenarios, summary)
	}

	checkpoint, err := evalBundleCheckpoint(spec.CheckpointSize)
	if err != nil {
		return EvalBundle{}, err
	}
	indexes := slices.Sorted(maps.Keys(cited))
	if indexes[len(indexes)-1] >= checkpoint.TreeSize {
		return EvalBundle{}, errEvalWaitCheckpoint
	}
	for _, index := range indexes {
		entry, err := model.GetFpLogEntry(index)
		if err != nil {
			return EvalBundle{}, err
		}
		proof, err := ProveInclusion(index, checkpoint.TreeSize)
		if err != nil {
			return EvalBundle{}, err
		}
		hashes := make([]string, len(proof))
		for i, h := range proof {
			hashes[i] = hex.EncodeToString(h[:])
		}
		bundle.Source.Entries = append(bundle.Source.Entries, EvalBundleEntry{Index: index, CanonicalJSON: string(entry.CanonicalJSON), Proof: hashes})
	}
	bundle.Source.Checkpoint = checkpoint.SignedNote
	if bundle.Source.VKey, err = evalCheckpointVKey(db, checkpoint); err != nil {
		return EvalBundle{}, err
	}
	return bundle, nil
}

// evalManifestSHA256 is the hex SHA-256 of a scenario manifest's text, or
// false when the text is not canonical JSON of an fp-eval-manifest/v1
// object.
func evalManifestSHA256(text string) (string, bool) {
	canonical, err := CanonicalJSON(json.RawMessage(text))
	var head struct {
		Schema string `json:"schema"`
	}
	if err != nil || string(canonical) != text || common.UnmarshalJsonStr(text, &head) != nil || head.Schema != EvalManifestSchemaV1 {
		return "", false
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:]), true
}

// evalManifestAnnotation is the earliest annotation of method entry
// methodIndex that registers manifest ("eval_manifest sha256:<hex>"), as a
// source entry; errEvalManifest when the manifest is not one or none does.
func evalManifestAnnotation(db *gorm.DB, manifest string, methodIndex int64) (evalSourceEntry, error) {
	sum, ok := evalManifestSHA256(manifest)
	if !ok {
		return evalSourceEntry{}, errEvalManifest
	}
	entries, err := model.ListFpLogEntriesTx(db, model.FpLogEntryFilter{Type: string(LogEntryAnnotation),
		Subject: "entry:" + strconv.FormatInt(methodIndex, 10)}, 0, 0)
	if err != nil {
		return evalSourceEntry{}, err
	}
	for _, e := range entries {
		var envelope struct {
			Time int64          `json:"time"`
			Body AnnotationBody `json:"body"`
		}
		if err := common.UnmarshalJsonStr(string(e.CanonicalJSON), &envelope); err != nil {
			return evalSourceEntry{}, fmt.Errorf("fingerprint: decode log entry %d: %w", e.LogIndex, err)
		}
		if envelope.Body.TargetLogIndex == methodIndex && envelope.Body.Note == evalManifestNotePrefix+sum {
			return evalSourceEntry{index: e.LogIndex, typ: LogEntryAnnotation, time: envelope.Time}, nil
		}
	}
	return evalSourceEntry{}, errEvalManifest
}

// checkEvalBundleManifest checks a bundle's manifest at its import: an
// fp-eval-manifest/v1 text whose SHA-256 an embedded annotation of the
// bundle's method entry registers, no later than the start of every run.
func checkEvalBundleManifest(bundle EvalBundle, src evalSourceLog, method evalSourceMethod) error {
	sum, ok := evalManifestSHA256(bundle.Manifest)
	if !ok {
		return errEvalManifest
	}
	for _, index := range slices.Sorted(maps.Keys(src.entries)) {
		e := src.entries[index]
		var body AnnotationBody
		if e.typ != LogEntryAnnotation || common.Unmarshal(e.body, &body) != nil || body.TargetLogIndex != method.index ||
			body.Note != evalManifestNotePrefix+sum {
			continue
		}
		for _, r := range bundle.Runs {
			if e.time > r.Audit.StartedAt {
				return errEvalManifest
			}
		}
		return nil
	}
	return errEvalManifest
}

// evalRunAudit is the audit record of a finished lab run that sent probes,
// citing the entries of this log, as an audit entry would carry it.
func evalRunAudit(db *gorm.DB, run *model.FpRun) (AuditBody, error) {
	refs, err := RunLogRefs(db, run)
	if err != nil {
		return AuditBody{}, err
	}
	var record AuditRecord
	if run.LayerResults != "" {
		if err := common.UnmarshalJsonStr(string(run.LayerResults), &record); err != nil {
			return AuditBody{}, fmt.Errorf("fingerprint: decode the record of run %d: %w", run.Id, err)
		}
	}
	rows, err := model.ListFpProbeResultsTx(db, run.Id, "", "")
	if err != nil {
		return AuditBody{}, err
	}
	return BuildAuditBody(run, refs, record, rows)
}

// evalBundleCheckpoint is the stored checkpoint of tree size size, the
// latest one when size is 0.
func evalBundleCheckpoint(size int64) (*model.FpCheckpoint, error) {
	if size == 0 {
		checkpoint, err := model.GetLatestFpCheckpoint()
		if err == nil && checkpoint == nil {
			err = errEvalWaitCheckpoint
		}
		return checkpoint, err
	}
	checkpoint, err := model.GetFpCheckpoint(size)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, common.NewMessage("Checkpoint {{size}} was not found", map[string]any{"size": size})
	}
	return checkpoint, err
}

// evalCheckpointVKey is the first verifier key listed for the checkpoint's
// tree size whose signature the checkpoint carries. It depends on stored
// rows only, so an import can rebuild the same bundle after a key rotation.
func evalCheckpointVKey(db *gorm.DB, checkpoint *model.FpCheckpoint) (string, error) {
	_, keys, err := latestLogKeys(db, checkpoint.TreeSize)
	if err != nil {
		return "", err
	}
	for _, vkey := range keys.LogVerifierKeys {
		verifier, err := note.NewVerifier(vkey)
		if err != nil {
			continue
		}
		if _, err := note.Open([]byte(checkpoint.SignedNote), note.VerifierList(verifier)); err == nil {
			return vkey, nil
		}
	}
	return "", fmt.Errorf("fingerprint: checkpoint %d carries no signature of a key listed for it", checkpoint.TreeSize)
}

// evalSourceEntry is a verified entry of a bundle's source log.
type evalSourceEntry struct {
	index int64
	typ   LogEntryType
	time  int64
	body  json.RawMessage
}

// evalSourceLog is a bundle's source log as its checkpoint states it, with
// the embedded entries that verified against it, by index.
type evalSourceLog struct {
	size    int64
	root    tlog.Hash
	entries map[int64]evalSourceEntry
}

// evalSourceMethod is the bundle's method entry and its definition.
type evalSourceMethod struct {
	evalSourceEntry
	definition json.RawMessage
}

// ImportEvalBundle checks a lab evidence bundle and logs one eval entry per
// evaluation key, with its fp_eval_results row (dt §3.10.4). It refuses,
// writing nothing, a body over EvalBundleMaxBytes; before the log exists;
// bytes that are not the canonical form of a fp-eval-bundle/v1 bundle;
// source entries whose proofs do not verify against the signed checkpoint;
// criteria that differ from the method entry's; a bundle without runs; a
// run that breaks a rule (its model, method, lab tags and key, cited
// entries, the method entry and each batch commit no later than its
// start); summaries that differ
// from the counting rule's; for this log's own origin, a bundle other than
// the one BuildEvalBundle gives now for its checkpoint and time; and a
// method whose definition is not logged here. A bundle already imported
// is answered with its entries and Created false. Only a root browser
// session may call it: it writes permanent entries from an uploaded file.
func ImportEvalBundle(ctx context.Context, body []byte) (EvalImportResult, error) {
	if len(body) > EvalBundleMaxBytes {
		return EvalImportResult{}, errEvalBundleTooLarge
	}
	db := model.DB.WithContext(ctx)
	state, err := model.GetFpLogState(db)
	if err != nil {
		return EvalImportResult{}, err
	}
	if state == nil {
		return EvalImportResult{}, ErrLogNotInitialized
	}
	// Re-encoding the typed bundle drops every member the structs do not
	// declare, at any depth, and fixes one byte form: one comparison
	// refuses unknown members and makes the hash that of the canonical form.
	var bundle EvalBundle
	if err := common.Unmarshal(body, &bundle); err != nil {
		return EvalImportResult{}, errEvalBundleForm
	}
	canonical, err := CanonicalJSON(bundle)
	if err != nil || !bytes.Equal(canonical, body) || bundle.Schema != EvalBundleSchemaV2 || bundle.Environment != EvalEnvironmentLab {
		return EvalImportResult{}, errEvalBundleForm
	}
	sum := sha256.Sum256(body)
	dataSHA256 := hex.EncodeToString(sum[:])
	subject := evalBundleSubjectPrefix + dataSHA256
	if imported, err := evalImportedEntries(db, subject, dataSHA256); err != nil || len(imported.Entries) > 0 {
		return imported, err
	}

	src, err := checkEvalBundleSource(bundle.Source)
	if err != nil {
		return EvalImportResult{}, err
	}
	method, evaluation, err := checkEvalBundleCriteria(bundle, src)
	if err != nil {
		return EvalImportResult{}, err
	}
	now := CurrentDeps().Now().Unix()
	baselines, err := checkEvalBundleRuns(bundle, src, method, evaluation, now)
	if err != nil {
		return EvalImportResult{}, err
	}
	if err := checkEvalBundleManifest(bundle, src, method); err != nil {
		return EvalImportResult{}, err
	}
	for _, s := range bundle.Scenarios {
		want, err := SummarizeEvalScenario(s.Key, s.Criterion, bundle.Runs)
		if err != nil {
			return EvalImportResult{}, errEvalBundleSummaries
		}
		wantJSON, err := CanonicalJSON(want)
		if err != nil {
			return EvalImportResult{}, err
		}
		gotJSON, err := CanonicalJSON(s)
		if err != nil || !bytes.Equal(wantJSON, gotJSON) {
			return EvalImportResult{}, errEvalBundleSummaries
		}
	}

	targetVersion, targetIndex := bundle.MethodVersion, method.index
	if bundle.Source.Origin == state.Origin {
		if err := checkEvalSameOrigin(ctx, db, bundle, src, body); err != nil {
			return EvalImportResult{}, err
		}
	} else if targetVersion, targetIndex, err = evalTargetMethod(db, method.definition); err != nil {
		return EvalImportResult{}, err
	}
	baselineIndex, baselineID, err := evalTargetBaseline(db, bundle.Model, src, baselines)
	if err != nil {
		return EvalImportResult{}, err
	}

	ref := EvalBundleRef{
		SourceOrigin:             bundle.Source.Origin,
		SourceVKey:               bundle.Source.VKey,
		SourceCheckpointSize:     src.size,
		SourceCheckpointRoot:     hex.EncodeToString(src.root[:]),
		SourceMethodVersion:      bundle.MethodVersion,
		SourceMethodLogIndex:     method.index,
		SourceBaselineLogIndexes: baselines,
	}
	var result EvalImportResult
	err = retryLogTx(ctx, func(tx *gorm.DB) error {
		result = EvalImportResult{DataSHA256: dataSHA256, Created: true, Entries: []EvalImportEntry{}}
		rows := make([]model.FpEvalResult, len(bundle.Scenarios))
		bodies := make([]EvalBody, len(bundle.Scenarios))
		for i, s := range bundle.Scenarios {
			bodies[i] = EvalBody{
				Model:            bundle.Model,
				MethodVersion:    targetVersion,
				MethodLogIndex:   targetIndex,
				BaselineLogIndex: baselineIndex,
				Source:           EvalSourceE2EEvaluation,
				Environment:      EvalEnvironmentLab,
				Scenario:         s.Key,
				Criterion:        s.Criterion,
				N:                s.N,
				Detections:       s.Detections,
				CILo:             s.CILo,
				CIHi:             s.CIHi,
				PValues:          s.PValues,
				Aborted:          len(s.AbortedRunIDs),
				NotApplicable:    len(s.NotApplicableRunIDs),
				DataSHA256:       dataSHA256,
				Bundle:           &ref,
			}
			values, err := common.Marshal(evalImportValues{PAudit: s.PValues})
			if err != nil {
				return err
			}
			detail, err := CanonicalJSON(evalImportDetail{Source: EvalSourceE2EEvaluation, Environment: EvalEnvironmentLab, Model: bundle.Model,
				Criterion: s.Criterion, DataSHA256: dataSHA256, Aborted: len(s.AbortedRunIDs), NotApplicable: len(s.NotApplicableRunIDs), Bundle: ref})
			if err != nil {
				return err
			}
			rows[i] = model.FpEvalResult{MethodVersion: targetVersion, BaselineId: baselineID, Scenario: s.Key, N: s.N, Detections: s.Detections,
				CiLo: s.CILo, CiHi: s.CIHi, FprValues: model.LongText(values), Detail: string(detail), CreatedAt: now, LogIndex: model.FpLogIndexNone}
		}
		if err := model.InsertFpEvalResults(tx, rows); err != nil {
			return err
		}
		for i := range rows {
			bodies[i].EvalID = rows[i].Id
			// The first append claims the subject under the log lock, so
			// two imports of one file, on any nodes, log it once.
			e, err := AppendLogEntryTx(tx, LogAppend{Type: LogEntryEval, Body: bodies[i], ModelKey: bundle.Model, Subject: subject, UniqueSubject: i == 0})
			if err != nil {
				return err
			}
			if err := model.SetFpLogIndex(tx, &model.FpEvalResult{}, rows[i].Id, e.Index); err != nil {
				return err
			}
			result.Entries = append(result.Entries, EvalImportEntry{Scenario: bodies[i].Scenario, EvalID: rows[i].Id, LogIndex: e.Index})
		}
		return nil
	})
	if errors.Is(err, ErrLogSubjectExists) {
		return evalImportedEntries(model.DB.WithContext(ctx), subject, dataSHA256)
	}
	if err != nil {
		return EvalImportResult{}, err
	}
	common.SysLog(common.LogText("fingerprint evaluation bundle %s imported: %d bytes, %d runs, %d eval entries",
		dataSHA256, len(body), len(bundle.Runs), len(result.Entries)))
	return result, nil
}

// evalImportValues is the fpr_values of an imported row: the counted runs'
// p_audit values, ascending, in the shape of a calibration row's.
type evalImportValues struct {
	PAudit []float64 `json:"p_audit"`
}

// evalImportDetail is the detail of an imported row.
type evalImportDetail struct {
	Source      string `json:"source"`
	Environment string `json:"environment"`
	Model       string `json:"model"`
	Criterion   string `json:"criterion"`
	DataSHA256  string `json:"data_sha256"`
	Aborted     int    `json:"aborted"`
	// NotApplicable counts the runs a layer key did not count.
	NotApplicable int           `json:"not_applicable"`
	Bundle        EvalBundleRef `json:"bundle"`
}

// evalImportedEntries are the eval entries logged for subject, Created
// false; none when the bundle was not imported.
func evalImportedEntries(db *gorm.DB, subject, dataSHA256 string) (EvalImportResult, error) {
	result := EvalImportResult{DataSHA256: dataSHA256, Entries: []EvalImportEntry{}}
	entries, err := model.ListFpLogEntriesTx(db, model.FpLogEntryFilter{Type: string(LogEntryEval), Subject: subject}, 0, 0)
	if err != nil {
		return EvalImportResult{}, err
	}
	for _, e := range entries {
		var envelope struct {
			Body EvalBody `json:"body"`
		}
		if err := common.UnmarshalJsonStr(string(e.CanonicalJSON), &envelope); err != nil {
			return EvalImportResult{}, fmt.Errorf("fingerprint: decode log entry %d: %w", e.LogIndex, err)
		}
		result.Entries = append(result.Entries, EvalImportEntry{Scenario: envelope.Body.Scenario, EvalID: envelope.Body.EvalID, LogIndex: e.LogIndex})
	}
	return result, nil
}

// checkEvalBundleSource opens the bundle's checkpoint with its verifier key,
// whose name must be the source origin, and checks every embedded entry:
// strictly ascending indexes inside the tree, canonical fp-log/v1 bytes and
// an inclusion proof under the checkpoint's root.
func checkEvalBundleSource(src EvalBundleSource) (evalSourceLog, error) {
	if ValidateLogOrigin(src.Origin) != nil {
		return evalSourceLog{}, errEvalBundleProofs
	}
	verifier, err := note.NewVerifier(src.VKey)
	if err != nil || verifier.Name() != src.Origin {
		return evalSourceLog{}, errEvalBundleProofs
	}
	n, err := note.Open([]byte(src.Checkpoint), note.VerifierList(verifier))
	if err != nil {
		return evalSourceLog{}, errEvalBundleProofs
	}
	lines := strings.Split(n.Text, "\n")
	if len(lines) != 4 || lines[0] != src.Origin || lines[3] != "" {
		return evalSourceLog{}, errEvalBundleProofs
	}
	size, err := strconv.ParseInt(lines[1], 10, 64)
	root, rootErr := base64.StdEncoding.DecodeString(lines[2])
	if err != nil || size < 1 || strconv.FormatInt(size, 10) != lines[1] || rootErr != nil || len(root) != tlog.HashSize {
		return evalSourceLog{}, errEvalBundleProofs
	}
	log := evalSourceLog{size: size, entries: map[int64]evalSourceEntry{}}
	copy(log.root[:], root)
	previous := int64(-1)
	for _, e := range src.Entries {
		if e.Index <= previous || e.Index >= size {
			return evalSourceLog{}, errEvalBundleProofs
		}
		previous = e.Index
		text := []byte(e.CanonicalJSON)
		canonical, err := CanonicalJSON(json.RawMessage(text))
		if err != nil || !bytes.Equal(canonical, text) {
			return evalSourceLog{}, errEvalBundleProofs
		}
		var envelope struct {
			Schema string          `json:"schema"`
			Type   LogEntryType    `json:"type"`
			Time   int64           `json:"time"`
			Body   json.RawMessage `json:"body"`
		}
		if err := common.Unmarshal(text, &envelope); err != nil || envelope.Schema != LogEntrySchemaV1 {
			return evalSourceLog{}, errEvalBundleProofs
		}
		proof := make(tlog.RecordProof, len(e.Proof))
		for i, h := range e.Proof {
			if proof[i], err = parseLogHash(h); err != nil {
				return evalSourceLog{}, errEvalBundleProofs
			}
		}
		if tlog.CheckRecord(proof, size, log.root, e.Index, tlog.RecordHash(text)) != nil {
			return evalSourceLog{}, errEvalBundleProofs
		}
		log.entries[e.Index] = evalSourceEntry{index: e.Index, typ: envelope.Type, time: envelope.Time, body: envelope.Body}
	}
	return log, nil
}

// checkEvalBundleCriteria finds the one embedded method entry of the
// bundle's method version and checks that its audit.evaluation has exactly
// the bundle's keys, each with the bundle's criterion, all parsable.
func checkEvalBundleCriteria(bundle EvalBundle, src evalSourceLog) (evalSourceMethod, map[string]string, error) {
	fail := errEvalBundleCriteria(bundle.MethodVersion)
	var method *evalSourceMethod
	for _, index := range slices.Sorted(maps.Keys(src.entries)) {
		e := src.entries[index]
		if e.typ != LogEntryMethod {
			continue
		}
		var body struct {
			Version    string          `json:"version"`
			Definition json.RawMessage `json:"definition"`
		}
		if common.Unmarshal(e.body, &body) != nil {
			return evalSourceMethod{}, nil, fail
		}
		if body.Version != bundle.MethodVersion {
			continue
		}
		if method != nil {
			return evalSourceMethod{}, nil, fail
		}
		method = &evalSourceMethod{evalSourceEntry: e, definition: body.Definition}
	}
	if method == nil {
		return evalSourceMethod{}, nil, fail
	}
	var def struct {
		Suite struct {
			Audit *struct {
				Evaluation map[string]string `json:"evaluation"`
			} `json:"audit"`
		} `json:"suite"`
	}
	if common.Unmarshal(method.definition, &def) != nil || def.Suite.Audit == nil {
		return evalSourceMethod{}, nil, fail
	}
	evaluation := def.Suite.Audit.Evaluation
	keys := slices.Sorted(maps.Keys(evaluation))
	if len(keys) == 0 || len(bundle.Scenarios) != len(keys) {
		return evalSourceMethod{}, nil, fail
	}
	for i, s := range bundle.Scenarios {
		if s.Key != keys[i] || s.Criterion != evaluation[s.Key] {
			return evalSourceMethod{}, nil, fail
		}
		if _, _, err := parseEvalKeyBase(s.Key); err != nil {
			return evalSourceMethod{}, nil, fail
		}
		if _, err := ParseEvalCriterion(s.Criterion); err != nil {
			return evalSourceMethod{}, nil, fail
		}
	}
	return *method, evaluation, nil
}

// checkEvalBundleRuns checks the run rules of dt §3.10.4 step 5 and returns
// the source baseline entries the runs cite, ascending. Runs and unsent
// run ids are strictly ascending and disjoint. Each run is a lab e2e
// evaluation run of the bundle's model under its method entry, tagged with
// a scenario that has a key; it cites an embedded baseline entry of the
// model and, per batch, an embedded batch_commit entry of that batch and
// layer; the method entry (pre-registration) and every cited commit
// (committed before use) are no later than its start; it finished by the
// bundle's time, which is not in the future; and it states its fillers,
// more than none exactly when its scenario is probe_aware. A bundle without
// a run or an unsent run id is refused, as the export refuses to build one.
func checkEvalBundleRuns(bundle EvalBundle, src evalSourceLog, method evalSourceMethod, evaluation map[string]string, now int64) ([]int64, error) {
	if len(bundle.Runs)+len(bundle.UnsentRunIDs) == 0 {
		return nil, errEvalNoRuns(bundle.Model, bundle.MethodVersion)
	}
	baselines := []int64{}
	sent := map[int64]bool{}
	previous := int64(0)
	for _, r := range bundle.Runs {
		a := r.Audit
		fail := errEvalRunRules(a.RunID)
		if a.RunID <= previous {
			return nil, fail
		}
		previous = a.RunID
		sent[a.RunID] = true
		if a.Model != bundle.Model || a.MethodVersion != bundle.MethodVersion || a.MethodLogIndex != method.index ||
			a.NetworkPolicy != model.FpNetworkPolicyLab || a.Kind != model.FpRunKindE2E || a.TriggerKind != model.FpTriggerEval ||
			a.ProbesSent <= 0 || !evalKeysCover(evaluation, r.Scenario) {
			return nil, fail
		}
		if method.time > a.StartedAt || a.FinishedAt > bundle.CreatedAt || bundle.CreatedAt > now {
			return nil, fail
		}
		if a.Fillers == nil || *a.Fillers < 0 || (*a.Fillers > 0) != (evalScenarioBase(r.Scenario) == evalScenarioProbeAware) {
			return nil, fail
		}
		baseline, ok := src.entries[a.BaselineLogIndex]
		var baselineBody struct {
			Model string `json:"model"`
		}
		if !ok || baseline.typ != LogEntryBaseline || common.Unmarshal(baseline.body, &baselineBody) != nil || baselineBody.Model != bundle.Model {
			return nil, fail
		}
		for _, b := range a.Batches {
			commit, ok := src.entries[b.CommitLogIndex]
			var commitBody struct {
				BatchID string `json:"batch_id"`
				Layer   string `json:"layer"`
			}
			if !ok || commit.typ != LogEntryBatchCommit || common.Unmarshal(commit.body, &commitBody) != nil ||
				commitBody.BatchID != b.BatchID || commitBody.Layer != b.Layer || commit.time > a.StartedAt {
				return nil, fail
			}
		}
		if !slices.Contains(baselines, a.BaselineLogIndex) {
			baselines = append(baselines, a.BaselineLogIndex)
		}
	}
	previous = 0
	for _, id := range bundle.UnsentRunIDs {
		if id <= previous || sent[id] || bundle.CreatedAt > now {
			return nil, errEvalRunRules(id)
		}
		previous = id
	}
	slices.Sort(baselines)
	return baselines, nil
}

// checkEvalSameOrigin checks a bundle of this log's own origin: its key is
// listed for its checkpoint's tree size, the stored checkpoint of that size
// has its root, and BuildEvalBundle gives exactly its bytes for the same
// model, method version, checkpoint and time. That proves the bundle holds
// every finished evaluation run of the pair here, as the rows give them.
func checkEvalSameOrigin(ctx context.Context, db *gorm.DB, bundle EvalBundle, src evalSourceLog, body []byte) error {
	_, keys, err := latestLogKeys(db, src.size)
	if err != nil {
		return err
	}
	if !slices.Contains(keys.LogVerifierKeys, bundle.Source.VKey) {
		return errEvalBundleIncomplete
	}
	checkpoint, err := model.GetFpCheckpoint(src.size)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errEvalBundleIncomplete
	}
	if err != nil {
		return err
	}
	if checkpoint.RootHash != hex.EncodeToString(src.root[:]) {
		return errEvalBundleIncomplete
	}
	rebuilt, err := BuildEvalBundle(ctx, EvalBundleSpec{Model: bundle.Model, MethodVersion: bundle.MethodVersion,
		CheckpointSize: src.size, CreatedAt: bundle.CreatedAt, Manifest: bundle.Manifest})
	if err != nil {
		return err
	}
	if !bytes.Equal(rebuilt, body) {
		return errEvalBundleIncomplete
	}
	return nil
}

// evalTargetMethod is the newest method entry of this log whose definition
// equals definition apart from the version member: the evaluated method
// under its name here.
func evalTargetMethod(db *gorm.DB, definition json.RawMessage) (string, int64, error) {
	want, err := methodDefinitionWithoutVersion(definition)
	if err != nil {
		return "", 0, errEvalMethodNotLogged
	}
	entries, err := model.ListFpLogEntriesTx(db, model.FpLogEntryFilter{Type: string(LogEntryMethod)}, 0, 0)
	if err != nil {
		return "", 0, err
	}
	for i := len(entries) - 1; i >= 0; i-- {
		var envelope struct {
			Body struct {
				Version    string          `json:"version"`
				Definition json.RawMessage `json:"definition"`
			} `json:"body"`
		}
		if err := common.UnmarshalJsonStr(string(entries[i].CanonicalJSON), &envelope); err != nil {
			return "", 0, fmt.Errorf("fingerprint: decode log entry %d: %w", entries[i].LogIndex, err)
		}
		if got, err := methodDefinitionWithoutVersion(envelope.Body.Definition); err == nil && bytes.Equal(got, want) {
			return envelope.Body.Version, entries[i].LogIndex, nil
		}
	}
	return "", 0, errEvalMethodNotLogged
}

// methodDefinitionWithoutVersion is the canonical form of a method
// definition without its version member.
func methodDefinitionWithoutVersion(definition json.RawMessage) ([]byte, error) {
	var members map[string]json.RawMessage
	if err := common.Unmarshal(definition, &members); err != nil {
		return nil, err
	}
	if members == nil {
		return nil, errors.New("fingerprint: a method definition is an object")
	}
	delete(members, "version")
	return CanonicalJSON(members)
}

// evalTargetBaseline maps the one source baseline entry every run cites to
// the newest baseline entry here with the same model and data hash: its
// index and baseline id. Runs citing several baselines, or none here, give
// -1 and 0.
func evalTargetBaseline(db *gorm.DB, modelKey string, src evalSourceLog, baselines []int64) (int64, int64, error) {
	if len(baselines) != 1 {
		return model.FpLogIndexNone, 0, nil
	}
	type baselineBody struct {
		BaselineID int64  `json:"baseline_id"`
		Model      string `json:"model"`
		DataSHA256 string `json:"data_sha256"`
	}
	var source baselineBody
	if err := common.Unmarshal(src.entries[baselines[0]].body, &source); err != nil || source.DataSHA256 == "" {
		return model.FpLogIndexNone, 0, nil
	}
	entries, err := model.ListFpLogEntriesTx(db, model.FpLogEntryFilter{Type: string(LogEntryBaseline), ModelKey: modelKey}, 0, 0)
	if err != nil {
		return 0, 0, err
	}
	for i := len(entries) - 1; i >= 0; i-- {
		var envelope struct {
			Body baselineBody `json:"body"`
		}
		if err := common.UnmarshalJsonStr(string(entries[i].CanonicalJSON), &envelope); err != nil {
			return 0, 0, fmt.Errorf("fingerprint: decode log entry %d: %w", entries[i].LogIndex, err)
		}
		if envelope.Body.Model == modelKey && envelope.Body.DataSHA256 == source.DataSHA256 {
			return entries[i].LogIndex, envelope.Body.BaselineID, nil
		}
	}
	return model.FpLogIndexNone, 0, nil
}
