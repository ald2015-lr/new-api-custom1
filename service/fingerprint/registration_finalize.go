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
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
)

// stepFinalize seals the KBF and FC batches (status draft: committing them
// needs the transparency log of phase 2) and writes the baseline data and
// the measured token framing, together, so a resumed run never stores a
// batch or a framing twice.
func (r *registrationRun) stepFinalize() error {
	if r.done(stepFinalize) {
		return nil
	}
	r.begin(stepFinalize)
	rows, err := model.ListFpProbeResults(r.run.Id, "", "")
	if err != nil {
		return err
	}
	ref := r.target.ref
	data := &BaselineData{
		ModelKey:       ref.ModelKey,
		SourceType:     ref.SourceType,
		Vendor:         ref.Vendor,
		Protocol:       r.target.protocol,
		MethodVersion:  r.run.MethodVersion,
		RunID:          r.run.Id,
		Profile:        r.target.own,
		L1:             r.state.L1[sourceTarget],
		L3:             r.state.L3,
		L0:             r.state.L0,
		Discriminators: []BaselineDiscriminator{},
	}
	var batches []*model.FpProbeBatch
	if r.layer(LayerKBF) {
		kbfBatches, kbf, err := r.kbfBaseline(rows)
		if err != nil {
			return err
		}
		batches, data.KBF = append(batches, kbfBatches...), kbf
	}
	if r.layer(LayerFC) {
		fcBatches, fc, err := r.fcBaseline()
		if err != nil {
			return err
		}
		batches, data.FC = append(batches, fcBatches...), fc
	}
	if data.L3 != nil {
		data.L3.Reasoning = targetTokenStats(rows)
	}
	items := slices.Concat(r.state.KBF.Batches...)
	for _, src := range r.discs {
		disc := BaselineDiscriminator{
			ReferenceID: src.ref.Id,
			ModelKey:    src.ref.ModelKey,
			Vendor:      src.ref.Vendor,
			SourceType:  src.ref.SourceType,
			OwnProfile:  !src.substitutes || src.fallback,
			L1:          r.state.L1[src.key],
		}
		if r.layer(LayerKBF) {
			disc.G1, disc.G1Answers = disagreeRate(kbfAnswerPool(rows, sourceSubstitute+src.key), items)
		}
		data.Discriminators = append(data.Discriminators, disc)
	}
	r.state.BatchIDs = make([]string, len(batches))
	for i, batch := range batches {
		r.state.BatchIDs[i] = batch.BatchId
	}
	dataText, err := common.Marshal(data)
	if err != nil {
		return err
	}
	batchIDs, err := common.Marshal(r.state.BatchIDs)
	if err != nil {
		return err
	}
	framing, err := r.framingRow()
	if err != nil {
		return err
	}
	return r.commitStep(stepFinalize, stepCommit{
		batches: batches,
		framing: framing,
		baseline: map[string]any{
			"data":         model.LongText(dataText),
			"captured_at":  r.now(),
			"sample_count": baselineSampleCount(rows),
		},
		run: map[string]any{"batch_ids": model.LongText(batchIDs)},
	})
}

// kbfBaseline builds the KBF batches and the KBF part of the baseline data.
// R0, the honest per-answer disagreement rate of the substitution-rate
// estimate, is measured on the fresh passes over the batched items; only
// when they hold no valid answer does it fall back to k_self/n_self.
func (r *registrationRun) kbfBaseline(rows []model.FpProbeResult) ([]*model.FpProbeBatch, *BaselineKBF, error) {
	k := r.state.KBF
	data := &BaselineKBF{
		BatchIDs:               []string{},
		Domains:                map[string]int{},
		TargetItems:            r.progress.Options.KBFTargetItems,
		Rounds:                 k.Rounds,
		Stopped:                k.Stopped,
		Candidates:             k.Generated,
		KnownSkipped:           k.Known,
		RejectedDiscrimination: k.Rejected[kbfRejectedDiscrimination],
		RejectedStability:      k.Rejected[kbfRejectedStability],
		RejectedRecheck:        k.Rejected[kbfRejectedRecheck],
		ItemsPerRequest:        max(r.def.Suite.KBF.ItemsPerRequest, 1),
		KSelf:                  k.KSelf,
		NSelf:                  k.NSelf,
		P0:                     k.P0,
	}
	byID := make(map[string]*kbfCandidate, len(k.Candidates))
	for _, c := range k.Candidates {
		byID[c.ID] = c
	}
	var batches []*model.FpProbeBatch
	for _, ids := range k.Batches {
		items := make([]KBFBankItem, len(ids))
		for i, id := range ids {
			c := byID[id]
			items[i] = NewKBFBankItem(r.domains[c.Domain], probe.KBFItem{ID: c.ID, Subject: c.Subject, Ref: c.Ref, RefText: c.RefText})
			data.Domains[c.Domain]++
		}
		batch, _, err := BuildBatch(r.target.ref.ModelKey, r.run.MethodVersion, items)
		if err != nil {
			return nil, nil, err
		}
		batch.BaselineId = r.run.BaselineId
		batches = append(batches, batch)
		data.BatchIDs = append(data.BatchIDs, batch.BatchId)
		data.Items += len(ids)
	}
	data.R0, data.R0Answers = disagreeRate(kbfAnswerPool(rows, sourceFresh), slices.Concat(k.Batches...))
	if data.R0Answers == 0 && k.NSelf > 0 {
		data.R0 = float64(k.KSelf) / float64(k.NSelf)
	}
	return batches, data, nil
}

// fcBaseline builds the FC batches from the questions that got categories
// and the FC part of the baseline data.
func (r *registrationRun) fcBaseline() ([]*model.FpProbeBatch, *BaselineFC, error) {
	fc := r.def.Suite.FC
	data := &BaselineFC{
		BatchIDs:          []string{},
		Counts:            map[string][]int{},
		DerivationSamples: fc.DerivationSamples,
		ReferenceSamples:  fc.ReferenceSamples,
		HoldoutSamples:    fc.HoldoutSamples,
		SubstituteSamples: fc.SubstituteSamples,
		// Registration reads answers with AnswerText, which makes an empty
		// answer invalid.
		EmptyRule: FCEmptyRuleInvalid,
	}
	var usable []*fcQuestion
	for _, q := range r.state.FC.Questions {
		if q.Dropped != "" {
			data.Dropped++
			continue
		}
		usable = append(usable, q)
	}
	size := max(fc.QuestionsPerBatch, 1)
	minimum := r.def.Thresholds.FCMinQuestions
	groups := PartitionBatchItems(usable, size, minimum)
	if len(usable) < minimum || len(groups) == 0 {
		return nil, nil, fcShortage(len(usable), max(minimum, (size+1)/2))
	}
	r.state.FC.Batches = nil
	var batches []*model.FpProbeBatch
	for _, group := range groups {
		questions := make([]probe.FCQuestion, len(group))
		ids := make([]string, len(group))
		for i, q := range group {
			questions[i] = probe.FCQuestion{ID: q.ID, Prompt: q.Prompt, Categories: q.Categories, Separate: q.Separate}
			ids[i] = q.ID
			data.Counts[q.ID] = q.Counts
		}
		batch, _, err := BuildBatch(r.target.ref.ModelKey, r.run.MethodVersion, questions)
		if err != nil {
			return nil, nil, err
		}
		batch.BaselineId = r.run.BaselineId
		batches = append(batches, batch)
		data.BatchIDs = append(data.BatchIDs, batch.BatchId)
		r.state.FC.Batches = append(r.state.FC.Batches, ids)
	}
	data.Questions = len(data.Counts)
	return batches, data, nil
}

// isTargetAuditAnswer reports whether row is an answer of the target in
// audit conditions: its L1 counts, the KBF self-check and fresh passes and
// the FC derivation, reference and holdout answers.
func isTargetAuditAnswer(row model.FpProbeResult) bool {
	switch row.Layer {
	case LayerL1:
		return row.Source == sourceTarget
	case LayerKBF:
		return row.Source == sourceSelf || row.Source == sourceFresh
	case LayerFC:
		return row.Source == sourceFCDerivation || row.Source == sourceFCReference || row.Source == sourceFCHoldout
	}
	return false
}

// baselineSampleCount is the number of valid target answers in audit
// conditions (fp_baselines.sample_count).
func baselineSampleCount(rows []model.FpProbeResult) int {
	n := 0
	for _, row := range rows {
		if row.Valid && isTargetAuditAnswer(row) {
			n++
		}
	}
	return n
}

// targetTokenStats summarizes the reasoning and output tokens of the
// target's valid KBF and FC answers in audit conditions.
func targetTokenStats(rows []model.FpProbeResult) L3TokenStats {
	var out L3TokenStats
	var reasoning, output []float64
	for _, row := range rows {
		if !row.Valid || row.Layer == LayerL1 || !isTargetAuditAnswer(row) {
			continue
		}
		out.Samples++
		if row.ReasoningTokens >= 0 {
			out.ReasoningReported++
			reasoning = append(reasoning, float64(row.ReasoningTokens))
			if row.ReasoningTokens > 0 {
				out.ReasoningNonzero++
			}
		}
		if row.OutputTokens >= 0 {
			output = append(output, float64(row.OutputTokens))
		}
	}
	slices.Sort(reasoning)
	slices.Sort(output)
	if len(reasoning) > 0 {
		out.ReasoningMedian = stats.Quantile(reasoning, 0.5)
		out.ReasoningP95 = stats.Quantile(reasoning, 0.95)
	}
	if len(output) > 0 {
		out.OutputMedian = stats.Quantile(output, 0.5)
	}
	return out
}
