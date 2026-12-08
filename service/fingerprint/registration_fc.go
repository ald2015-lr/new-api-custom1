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
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
)

// The FC layer of a registration (spec §7.4, §8.1 step 3, with the
// reference split described below): the target writes new private finite-choice
// prompts in the style of the public examples, then answers each prompt in
// fresh single-turn requests DerivationSamples times (its frequent answers
// become the question's categories and decide the test columns; these
// answers are never counted), ReferenceSamples times (the reference row of
// the test) and HoldoutSamples more times (the honest pool of the
// calibration), and every discriminator answers it SubstituteSamples times
// (the substitution pools). Choosing the categories from the answers that
// are then counted would inflate the counts of the chosen categories and
// break the exchangeability the permutation test relies on. A run takes the
// FC layer right after L1, before the KBF generation rounds, whose budget
// check then counts what FC actually cost; neither layer reads the other's
// results.

// fcGenerationRounds bounds the requests that generate FC prompts.
const fcGenerationRounds = 4

// Reasons a question cannot be tested and is not batched: no derivation
// answer was frequent enough to become a category, or no reference answer
// was valid.
const (
	fcDroppedNoCategories = "no_categories"
	fcDroppedNoReference  = "no_reference_answers"
)

// fcQuestion is one generated FC question of a run.
type fcQuestion struct {
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
	// Categories, Separate and Counts are set by the question's step: the
	// categories and the column layout derived from the derivation answers
	// (probe.DeriveFCLayout), and the reference counts in category order
	// with the "other" count last.
	Categories []string `json:"categories,omitempty"`
	Separate   int      `json:"separate,omitempty"`
	Counts     []int    `json:"counts,omitempty"`
	// Valid is the number of valid reference answers.
	Valid   int    `json:"valid"`
	Dropped string `json:"dropped,omitempty"`
}

// fcState is the FC part of a run's working state.
type fcState struct {
	Questions []*fcQuestion `json:"questions"`
	// Batches are the question ids of each FC batch, set when the batches
	// are built.
	Batches [][]string `json:"batches,omitempty"`
}

func fcQuestionStep(i int) string {
	return fmt.Sprintf("fc_q%03d", i+1)
}

// stepFC generates the FC prompts and collects every question's answers.
func (r *registrationRun) stepFC() error {
	if !r.layer(LayerFC) {
		return nil
	}
	if !r.done(stepFCGenerate) {
		if err := r.fcGenerate(); err != nil {
			return err
		}
	}
	for i, q := range r.state.FC.Questions {
		if r.done(fcQuestionStep(i)) {
			continue
		}
		if err := r.fcAnswers(i, q); err != nil {
			return err
		}
	}
	return nil
}

// fcGenerate asks the target for twice the prompts still needed, with a
// rotating topic hint, until enough distinct usable prompts are collected or
// fcGenerationRounds requests were made. Fewer than the method's minimum of
// tested questions per audit stops the run.
func (r *registrationRun) fcGenerate() error {
	r.begin(stepFCGenerate)
	need := r.progress.Options.FCQuestions
	var prompts []string
	var rows []model.FpProbeResult
	seen := map[string]bool{}
	for round := 0; round < fcGenerationRounds && len(prompts) < need; round++ {
		hint := probe.FCDiversityHints[round%len(probe.FCDiversityHints)]
		call := r.target.newCall(probe.FCGenerationPrompt(2*(need-len(prompts)), hint), limitGeneration, false, false)
		outs, err := r.runCalls([]probeCall{call})
		if err != nil {
			return err
		}
		text, ok := generationText(outs[0])
		added := 0
		for _, prompt := range probe.ParseFCPrompts(text) {
			key := strings.Join(strings.Fields(strings.ToLower(prompt)), " ")
			if seen[key] {
				continue
			}
			seen[key] = true
			prompts = append(prompts, prompt)
			added++
		}
		row := r.resultRow(LayerFC, sourceGeneration, "prompts", round+1, 0, round, outs[0])
		row.Valid = ok
		row.AnswerNorm = strconv.Itoa(added)
		rows = append(rows, row)
	}
	if minimum := r.def.Thresholds.FCMinQuestions; len(prompts) < minimum {
		return fcShortage(len(prompts), minimum)
	}
	for _, prompt := range prompts[:min(len(prompts), need)] {
		r.state.FC.Questions = append(r.state.FC.Questions, &fcQuestion{ID: NewProbeItemID(), Prompt: prompt})
	}
	return r.commitStep(stepFCGenerate, stepCommit{rows: rows})
}

// fcAnswers collects the derivation, reference, holdout and substitute
// answers of question i, derives its categories and column layout from the
// valid derivation answers only (probe.DeriveFCLayout), counts the valid
// reference answers and categorizes every answer.
func (r *registrationRun) fcAnswers(i int, q *fcQuestion) error {
	step := fcQuestionStep(i)
	r.begin(step)
	fc := r.def.Suite.FC
	var calls []probeCall
	var sources []string
	for range fc.DerivationSamples {
		calls = append(calls, r.target.newCall(q.Prompt, limitFC, false, false))
		sources = append(sources, sourceFCDerivation)
	}
	for range fc.ReferenceSamples {
		calls = append(calls, r.target.newCall(q.Prompt, limitFC, false, false))
		sources = append(sources, sourceFCReference)
	}
	for range fc.HoldoutSamples {
		calls = append(calls, r.target.newCall(q.Prompt, limitFC, false, false))
		sources = append(sources, sourceFCHoldout)
	}
	for _, src := range r.discs {
		for range fc.SubstituteSamples {
			calls = append(calls, src.newCall(q.Prompt, limitFC, false, false))
			sources = append(sources, sourceSubstitute+src.key)
		}
	}
	outs, err := r.runCalls(calls)
	if err != nil {
		return err
	}
	norms := make([]string, len(outs))
	valid := make([]bool, len(outs))
	var derivation []string
	for k, out := range outs {
		text, invalid := AnswerText(out.resp, out.err)
		norms[k], valid[k] = probe.NormalizeFCAnswer(text), invalid == ""
		if valid[k] && sources[k] == sourceFCDerivation {
			derivation = append(derivation, norms[k])
		}
	}
	q.Categories, q.Separate = probe.DeriveFCLayout(derivation, fc.CategoryMinCount, fc.MaxCategories, fc.AuditSamples)
	q.Counts = make([]int, len(q.Categories)+1)
	q.Valid = 0
	question := probe.FCQuestion{ID: q.ID, Prompt: q.Prompt, Categories: q.Categories, Separate: q.Separate}
	samples := map[string]int{}
	rows := make([]model.FpProbeResult, len(outs))
	for k, out := range outs {
		sample := samples[sources[k]]
		samples[sources[k]]++
		row := r.resultRow(LayerFC, sources[k], q.ID, 0, sample, sample, out)
		row.Valid, row.AnswerNorm = valid[k], norms[k]
		if valid[k] {
			row.Category = question.Categorize(norms[k])
			if sources[k] == sourceFCReference {
				// Counts are in category order, "other" last.
				column := slices.Index(q.Categories, row.Category)
				if column < 0 {
					column = len(q.Categories)
				}
				q.Counts[column]++
				q.Valid++
			}
		}
		rows[k] = row
	}
	switch {
	case len(q.Categories) == 0:
		q.Dropped = fcDroppedNoCategories
	case q.Valid == 0:
		q.Dropped = fcDroppedNoReference
	}
	return r.commitStep(step, stepCommit{rows: rows})
}

// fcShortage reports too few usable FC questions.
func fcShortage(count, minimum int) error {
	return common.NewMessage("Only {{count}} usable FC questions were produced; at least {{min}} are needed",
		map[string]any{"count": count, "min": minimum})
}
