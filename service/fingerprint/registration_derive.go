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
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"

	"gorm.io/gorm"
)

// The baseline upgrade for the empty-answer rule (dr §15): a baseline
// registered while valid empty FC answers counted as the other category is
// re-derived, without any upstream request, from its registration's stored
// answers with those answers invalid. The derived baseline replaces it; its
// FC batches hold the same questions under new batch ids, and the old FC
// drafts are discarded, never deleted.

// FCEmptyInvalidRule names the derivation (BaselineDerivation.Rule), which
// the derived baseline's log entry carries as its revision.
const FCEmptyInvalidRule = "fc_empty_invalid_v1"

// Console messages of a baseline that cannot be derived.
const (
	errBaselineNotDerivable      = "Baseline {{id}} cannot be derived: it has been published or its batches are no longer drafts"
	errBaselineNoFC              = "Baseline {{id}} cannot be derived: only an active or stale baseline with an FC fingerprint can"
	errBaselineNotPassing        = "Baseline {{id}} cannot be derived: no honest simulated audit passes when empty FC answers are invalid"
	errMethodEmptyRule           = "Baseline {{id}} cannot be derived: the active method version does not treat empty FC answers as invalid"
	errBaselineDeriveNotAccepted = "Baseline {{id}} cannot be derived: the new calibration failed the acceptance ({{criteria}})"
)

// BaselineDerivation records how a derived baseline was made from another
// one (fp_baselines.data.derivation).
type BaselineDerivation struct {
	FromBaselineID int64  `json:"from_baseline_id"`
	Rule           string `json:"rule"`
	At             int64  `json:"at"`
}

// derivedFC is the FC part of a derived baseline: its data, its new draft
// batches (without the baseline id yet), the calibration pool and the
// number of target answers in audit conditions that became invalid.
type derivedFC struct {
	data      *BaselineFC
	batches   []*model.FpProbeBatch
	pool      *FCPool
	substFC   map[string]map[string][]string
	nowEmpty  int
	questions int
}

// DeriveBaselineFCEmptyInvalid derives from baseline baselineID a baseline
// whose FC layer treats empty answers as invalid (dr §15) and returns the
// new baseline's id. The baseline must be active or stale, never logged
// (and the transparency log not yet created: the step runs before
// genesis), with every FC batch a draft, and the active method must treat
// empty FC answers as invalid. Each question's categories, column layout
// and reference counts are recomputed from the registration's derivation
// and reference answers without the empty ones; a question left without a
// category or a valid reference answer is dropped. The new baseline copies
// the old data (KBF, L1, L3, L0 and discriminators, the KBF batches
// included) with the new FC section and data.derivation, keeps captured_at
// and the registration run, takes the active method version, and is
// calibrated again from the stored answers; a calibration that fails the
// acceptance gate of the method derives nothing. In one transaction it becomes
// active (the old one superseded), or stale like the old one, with the old
// one's drift check, its FC batches are stored as drafts with its id, the
// old FC drafts are discarded and the calibration and its evaluation
// results are written. No upstream request is made.
func DeriveBaselineFCEmptyInvalid(ctx context.Context, baselineID int64) (int64, error) {
	if _, err := DataKey(); err != nil {
		return 0, err
	}
	params := map[string]any{"id": baselineID}
	old, err := model.GetFpBaseline(baselineID)
	if err != nil {
		return 0, err
	}
	if err := derivableBaseline(old); err != nil {
		return 0, err
	}
	state, err := model.GetFpLogState(model.DB)
	if err != nil {
		return 0, err
	}
	if state != nil {
		return 0, common.NewMessage(errBaselineNotDerivable, params)
	}
	active, err := model.GetActiveFpMethodVersion()
	if err != nil {
		return 0, err
	}
	if active == nil {
		return 0, common.NewMessage(errNoAuditSuite)
	}
	def, err := LoadMethodDefinition(active)
	if err != nil {
		return 0, err
	}
	if def.Suite.Audit == nil {
		return 0, common.NewMessage(errNoAuditSuite)
	}
	if def.Suite.Audit.FC.EmptyAnswer != FCEmptyRuleInvalid {
		return 0, common.NewMessage(errMethodEmptyRule, params)
	}
	var data BaselineData
	if err := common.UnmarshalJsonStr(string(old.Data), &data); err != nil {
		return 0, fmt.Errorf("fingerprint: decode baseline %d: %w", old.Id, err)
	}
	var raw map[string]common.RawMessage
	if err := common.UnmarshalJsonStr(string(old.Data), &raw); err != nil {
		return 0, fmt.Errorf("fingerprint: decode baseline %d: %w", old.Id, err)
	}
	if data.FC == nil || len(data.FC.BatchIDs) == 0 || old.RegistrationRunId <= 0 {
		return 0, common.NewMessage(errBaselineNoFC, params)
	}
	rows, err := model.ListFpProbeResults(old.RegistrationRunId, "", "")
	if err != nil {
		return 0, err
	}
	fc, err := deriveFCEmptyInvalid(old, data, rows, def)
	if err != nil {
		return 0, err
	}
	in, err := derivedCalibrationInput(old, data, rows, fc)
	if err != nil {
		return 0, err
	}
	deps := CurrentDeps()
	report, err := Calibrate(in, def, deps)
	if err != nil {
		return 0, err
	}
	// The calibration acceptance gate, first as the registration's
	// activation reads it: nothing is derived, the old baseline stays as it
	// is, and root is told with the failed criteria.
	if refusal := report.Acceptance.Refusal(); refusal != "" {
		notifyBaselineNotAccepted(old.Id, refusal)
		return 0, common.NewMessage(errBaselineDeriveNotAccepted, map[string]any{"id": old.Id, "criteria": refusal})
	}
	honest := report.Honest
	if !(honest.PassRate > 0 && honest.Layers[judge.LayerKBF].Valid > 0 && honest.Layers[judge.LayerFC].Valid > 0) {
		return 0, common.NewMessage(errBaselineNotPassing, params)
	}
	report.MethodVersion = active.Version
	now := deps.Now().Unix()
	fcText, err := common.Marshal(fc.data)
	if err != nil {
		return 0, err
	}
	derivation, err := common.Marshal(BaselineDerivation{FromBaselineID: old.Id, Rule: FCEmptyInvalidRule, At: now})
	if err != nil {
		return 0, err
	}
	raw["fc"], raw["derivation"] = fcText, derivation
	newData, err := common.Marshal(raw)
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	derived := &model.FpBaseline{
		ReferenceId:       old.ReferenceId,
		ModelKey:          old.ModelKey,
		SourceType:        old.SourceType,
		MethodVersion:     active.Version,
		CapturedAt:        old.CapturedAt,
		SampleCount:       max(old.SampleCount-fc.nowEmpty, 0),
		Status:            model.FpBaselineStatusBuilding,
		Data:              model.LongText(newData),
		RegistrationRunId: old.RegistrationRunId,
		CreatedAt:         now,
		LogIndex:          model.FpLogIndexNone,
	}
	// Lock order: the baselines (the old one, the new one and the ones the
	// activation supersedes), then the batches.
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		locked, err := model.LockFpBaseline(tx, old.Id)
		if err != nil {
			return err
		}
		if err := derivableBaseline(locked); err != nil {
			return err
		}
		if err := model.CreateFpBaseline(tx, derived); err != nil {
			return err
		}
		report.BaselineID = derived.Id
		calibration, err := common.Marshal(report)
		if err != nil {
			return err
		}
		// The drift state carries over: a verified baseline stays verified,
		// and a stale one stays stale until a confirmed re-registration
		// (binding decision 4).
		fields := map[string]any{"calibration": model.LongText(calibration), "verified_at": locked.VerifiedAt, "drift_run_id": locked.DriftRunId}
		if err := model.ActivateFpBaselineInTx(tx, derived.Id, fields, nil); err != nil {
			return err
		}
		if locked.Status == model.FpBaselineStatusStale {
			staled, err := model.MarkFpBaselineStaleTx(tx, derived.Id, locked.StaleReason, locked.StaleAt)
			if err == nil && !staled {
				err = fmt.Errorf("fingerprint: derived baseline %d did not turn stale", derived.Id)
			}
			if err != nil {
				return err
			}
		}
		for _, batch := range fc.batches {
			batch.BaselineId = derived.Id
			if err := model.CreateFpProbeBatch(tx, batch); err != nil {
				return err
			}
		}
		discarded, err := DiscardDraftBatches(tx, old.Id, LayerFC)
		if err != nil {
			return err
		}
		if discarded < len(data.FC.BatchIDs) {
			// A batch of the old baseline left draft in the meantime.
			return common.NewMessage(errBaselineNotDerivable, params)
		}
		evals, err := calibrationEvalResults(report, now)
		if err != nil {
			return err
		}
		return model.InsertFpEvalResults(tx, evals)
	})
	if err != nil {
		return 0, err
	}
	common.SysLog(common.LogText("fingerprint baseline %d derived from baseline %d (%s): %d FC questions in %d draft batches, honest false-positive rate %.4f",
		derived.Id, old.Id, FCEmptyInvalidRule, fc.questions, len(fc.batches), report.Acceptance.FPR))
	return derived.Id, nil
}

// derivableBaseline refuses a baseline that is not active or stale, or
// that was logged.
func derivableBaseline(b *model.FpBaseline) error {
	params := map[string]any{"id": b.Id}
	if b.Status != model.FpBaselineStatusActive && b.Status != model.FpBaselineStatusStale {
		return common.NewMessage(errBaselineNoFC, params)
	}
	if b.LogIndex >= 0 {
		return common.NewMessage(errBaselineNotDerivable, params)
	}
	return nil
}

// fcRowValid reports whether a stored FC answer is valid under the
// empty-answer rule: valid and not empty.
func fcRowValid(row model.FpProbeResult) bool {
	return row.Valid && row.AnswerNorm != ""
}

// deriveFCEmptyInvalid recomputes the FC layer of baseline old (data) from
// its registration's FC answers (rows) with empty answers invalid, under
// def's FC rules: per old draft batch, in order, a new batch of the same
// questions minus the ones left untestable; a batch left with fewer than
// the method's minimum of questions is dropped, and with no batch left the
// derivation is refused.
func deriveFCEmptyInvalid(old *model.FpBaseline, data BaselineData, rows []model.FpProbeResult, def MethodDefinition) (*derivedFC, error) {
	params := map[string]any{"id": old.Id}
	suite := def.Suite.FC
	answers := map[string]map[string][]model.FpProbeResult{}
	out := &derivedFC{substFC: map[string]map[string][]string{}}
	for _, row := range rows {
		if row.Layer != LayerFC {
			continue
		}
		// A baseline already under the invalid rule (one derived before)
		// counted its empty answers out of the sample count.
		if data.FC.EmptyRule != FCEmptyRuleInvalid && row.Valid && row.AnswerNorm == "" && isTargetAuditAnswer(row) {
			out.nowEmpty++
		}
		if answers[row.ProbeId] == nil {
			answers[row.ProbeId] = map[string][]model.FpProbeResult{}
		}
		answers[row.ProbeId][row.Source] = append(answers[row.ProbeId][row.Source], row)
	}
	for _, bySource := range answers {
		for _, list := range bySource {
			slices.SortStableFunc(list, func(a, b model.FpProbeResult) int {
				return cmp.Or(cmp.Compare(a.SampleIdx, b.SampleIdx), cmp.Compare(a.Id, b.Id))
			})
		}
	}
	fc := &BaselineFC{
		BatchIDs:          []string{},
		Counts:            map[string][]int{},
		Dropped:           data.FC.Dropped,
		DerivationSamples: data.FC.DerivationSamples,
		ReferenceSamples:  data.FC.ReferenceSamples,
		HoldoutSamples:    data.FC.HoldoutSamples,
		SubstituteSamples: data.FC.SubstituteSamples,
		EmptyRule:         FCEmptyRuleInvalid,
	}
	pool := &FCPool{Batches: [][]string{}, Categories: map[string][]string{}, Separate: map[string]int{},
		Reference: map[string][]int{}, Honest: map[string][]string{}}
	minimum := max(def.Thresholds.FCMinQuestions, 1)
	usableTotal := 0
	for _, batchID := range data.FC.BatchIDs {
		batch, err := model.GetFpProbeBatchByBatchID(batchID)
		if err != nil {
			return nil, fmt.Errorf("fingerprint: FC batch %s of baseline %d: %w", batchID, old.Id, err)
		}
		if batch.BatchId != batchID || batch.Layer != LayerFC || batch.Status != model.FpBatchStatusDraft {
			return nil, common.NewMessage(errBaselineNotDerivable, params)
		}
		content, err := OpenBatch(batch)
		if err != nil {
			return nil, err
		}
		questions, err := content.FCQuestions()
		if err != nil {
			return nil, err
		}
		var kept []probe.FCQuestion
		for _, q := range questions {
			bySource := answers[q.ID]
			var derivation []string
			for _, row := range bySource[sourceFCDerivation] {
				if fcRowValid(row) {
					derivation = append(derivation, row.AnswerNorm)
				}
			}
			categories, separate := probe.DeriveFCLayout(derivation, suite.CategoryMinCount, suite.MaxCategories, suite.AuditSamples)
			question := probe.FCQuestion{ID: q.ID, Prompt: q.Prompt, Categories: categories, Separate: separate}
			counts := make([]int, len(categories)+1)
			valid := 0
			for _, row := range bySource[sourceFCReference] {
				if !fcRowValid(row) {
					continue
				}
				// Counts are in category order, "other" last.
				column := slices.Index(categories, question.Categorize(row.AnswerNorm))
				if column < 0 {
					column = len(categories)
				}
				counts[column]++
				valid++
			}
			if len(categories) == 0 || valid == 0 {
				fc.Dropped++
				continue
			}
			kept = append(kept, question)
			fc.Counts[q.ID] = counts
			pool.Categories[q.ID], pool.Separate[q.ID], pool.Reference[q.ID] = categories, separate, counts
			for source, list := range bySource {
				for _, row := range list {
					if !fcRowValid(row) {
						continue
					}
					category := question.Categorize(row.AnswerNorm)
					switch {
					case source == sourceFCHoldout:
						pool.Honest[q.ID] = append(pool.Honest[q.ID], category)
					case strings.HasPrefix(source, sourceSubstitute):
						if out.substFC[source] == nil {
							out.substFC[source] = map[string][]string{}
						}
						out.substFC[source][q.ID] = append(out.substFC[source][q.ID], category)
					}
				}
			}
		}
		usableTotal += len(kept)
		if len(kept) < minimum {
			for _, q := range kept {
				delete(fc.Counts, q.ID)
				fc.Dropped++
			}
			continue
		}
		row, _, err := BuildBatch(old.ModelKey, content.MethodVersion, kept)
		if err != nil {
			return nil, err
		}
		ids := make([]string, len(kept))
		for i, q := range kept {
			ids[i] = q.ID
		}
		out.batches = append(out.batches, row)
		fc.BatchIDs = append(fc.BatchIDs, row.BatchId)
		pool.Batches = append(pool.Batches, ids)
	}
	if len(out.batches) == 0 {
		return nil, fcShortage(usableTotal, minimum)
	}
	fc.Questions = len(fc.Counts)
	out.data, out.pool, out.questions = fc, pool, fc.Questions
	return out, nil
}

// derivedCalibrationInput is the calibration input of the derived baseline:
// the registration's random scope, the stored KBF answers and batches, the
// recomputed FC pools and the discriminators' pools.
func derivedCalibrationInput(old *model.FpBaseline, data BaselineData, rows []model.FpProbeResult, fc *derivedFC) (CalibrationInput, error) {
	in := CalibrationInput{
		Scope:       "run:" + strconv.FormatInt(old.RegistrationRunId, 10),
		ModelKey:    old.ModelKey,
		Family:      data.Vendor,
		FC:          fc.pool,
		Substitutes: []SubstitutePool{},
	}
	if data.L1 != nil {
		in.L1 = data.L1.Vector
	}
	if k := data.KBF; k != nil {
		batches := make([][]string, 0, len(k.BatchIDs))
		for _, batchID := range k.BatchIDs {
			batch, err := model.GetFpProbeBatchByBatchID(batchID)
			if err != nil {
				return CalibrationInput{}, fmt.Errorf("fingerprint: KBF batch %s of baseline %d: %w", batchID, old.Id, err)
			}
			content, err := OpenBatch(batch)
			if err != nil {
				return CalibrationInput{}, err
			}
			items, err := content.KBFItems()
			if err != nil {
				return CalibrationInput{}, err
			}
			ids := make([]string, len(items))
			for i, item := range items {
				ids[i] = item.ID
			}
			batches = append(batches, ids)
		}
		in.KBF = &KBFPool{P0: k.P0, KSelf: k.KSelf, NSelf: k.NSelf, ItemsPerRequest: k.ItemsPerRequest,
			Batches: batches, Honest: kbfAnswerPool(rows, sourceFresh)}
	}
	for _, disc := range data.Discriminators {
		source := sourceSubstitute + "disc_" + strconv.FormatInt(disc.ReferenceID, 10)
		sub := SubstitutePool{
			ReferenceID: disc.ReferenceID,
			ModelKey:    disc.ModelKey,
			Family:      disc.Vendor,
			KBF:         kbfAnswerPool(rows, source),
			FC:          fc.substFC[source],
		}
		if sub.FC == nil {
			sub.FC = map[string][]string{}
		}
		if disc.L1 != nil {
			sub.L1 = disc.L1.Vector
		}
		in.Substitutes = append(in.Substitutes, sub)
	}
	return in, nil
}
