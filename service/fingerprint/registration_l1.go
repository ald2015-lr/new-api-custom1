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
	"errors"
	"fmt"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
)

// l1ZeroUsageRetries is how many more times a usage-based L1 count is asked
// when the answer reported no input tokens (phase-0 report §4: about 7% of
// cut-off OpenAI answers report all-zero usage).
const l1ZeroUsageRetries = 3

// l1Unmeasurable is an L1 measurement that failed because of the source (no
// usage, unstable counts, a rejected count) rather than because the run
// failed.
type l1Unmeasurable struct{ *common.Message }

func (e l1Unmeasurable) Unwrap() error { return e.Message }

// stepL1 measures the L1 vector of the target, then of every discriminator
// (spec §8.1 step 1). The target's counts must be stable, or the run stops:
// an unstable reference cannot anchor a tokenizer check. A discriminator
// whose vector cannot be measured is recorded with the reason instead,
// because its vector only feeds the L1 library (the same-family rule).
func (r *registrationRun) stepL1() error {
	if !r.layer(LayerL1) {
		return nil
	}
	for _, src := range r.sources() {
		step := "l1_" + src.key
		if r.done(step) {
			continue
		}
		r.begin(step)
		record, rows, err := r.measureL1(src)
		var unmeasurable l1Unmeasurable
		if errors.As(err, &unmeasurable) && src != r.target {
			record = &BaselineL1{Family: src.ref.Vendor, Error: unmeasurable.Error()}
		} else if err != nil {
			return err
		}
		r.state.L1[src.key] = record
		if err := r.commitStep(step, stepCommit{rows: rows}); err != nil {
			return err
		}
	}
	return nil
}

// measureL1 counts every L1 string RegistrationRepeats times with the
// source's own audit parameters: with the free counting endpoint when the
// source has one, otherwise from the usage of a short answer, asking again
// up to l1ZeroUsageRetries times when the usage is missing. All counts of a
// string must be equal. It returns the probe results also when the
// measurement fails.
func (r *registrationRun) measureL1(src *referenceSource) (*BaselineL1, []model.FpProbeResult, error) {
	l1 := r.def.Suite.L1
	if len(l1.Strings) == 0 {
		return nil, nil, errors.New("fingerprint: the method has no L1 strings")
	}
	repeats := max(l1.RegistrationRepeats, 1)
	record := &BaselineL1{Method: l1MethodUsage, Family: src.ref.Vendor}

	// Find out whether the source counts for free.
	countCall := src.newCall(l1.Strings[0].Text, limitFC, false, true)
	countCall.count = true
	outs, err := r.runCalls([]probeCall{countCall})
	if err != nil {
		return nil, nil, err
	}
	switch {
	case outs[0].err == nil:
		record.Method = l1MethodCount
	case !errors.Is(outs[0].err, ErrCountUnsupported):
		return nil, nil, countRejected(src, outs[0].err)
	}

	calls := make([]probeCall, len(l1.Strings)*repeats)
	for i := range calls {
		calls[i] = src.newCall(l1.Strings[i/repeats].Text, limitFC, false, true)
		calls[i].count = record.Method == l1MethodCount
	}
	counts := make([]int, len(calls))
	pending := make([]int, len(calls))
	for i := range pending {
		pending[i] = i
	}
	var rows []model.FpProbeResult
	for attempt := 0; len(pending) > 0 && attempt <= l1ZeroUsageRetries; attempt++ {
		batch := make([]probeCall, len(pending))
		for k, i := range pending {
			batch[k] = calls[i]
		}
		outs, err := r.runCalls(batch)
		if err != nil {
			return nil, rows, err
		}
		var missing []int
		for k, i := range pending {
			out := outs[k]
			if calls[i].count && out.err != nil {
				return nil, rows, countRejected(src, out.err)
			}
			count := out.count
			if !calls[i].count {
				count = 0
				if input := out.resp.Usage.Input; input != nil && out.err == nil && out.resp.Status/100 == 2 {
					count = *input
				}
			}
			row := r.resultRow(LayerL1, src.key, l1.Strings[i/repeats].ID, 0, i%repeats, attempt, out)
			row.Valid = count > 0
			row.InputTokens = model.FpTokensMissing
			if count > 0 {
				row.InputTokens = count
				counts[i] = count
			} else {
				missing = append(missing, i)
			}
			rows = append(rows, row)
		}
		pending = missing
	}
	if len(pending) > 0 {
		return nil, rows, l1Unmeasurable{common.NewMessage("Reference {{id}} reported no input tokens for L1 string {{string}}",
			map[string]any{"id": src.ref.Id, "string": l1.Strings[pending[0]/repeats].ID})}
	}
	record.Vector = judge.L1Vector{}
	for s, str := range l1.Strings {
		values := counts[s*repeats : (s+1)*repeats]
		if slices.Min(values) != slices.Max(values) {
			return nil, rows, l1Unmeasurable{common.NewMessage("Reference {{id}} is unstable: L1 string {{string}} was counted as {{counts}}",
				map[string]any{"id": src.ref.Id, "string": str.ID, "counts": fmt.Sprint(values)})}
		}
		record.Vector[str.ID] = values[0]
	}
	return record, rows, nil
}

// countRejected reports a counting request the source refused.
func countRejected(src *referenceSource, err error) error {
	status := 0
	var upstream *UpstreamError
	if errors.As(err, &upstream) {
		status = upstream.Status
	}
	return l1Unmeasurable{common.NewMessage("Reference {{id}} rejected the request with HTTP {{status}}: {{message}}",
		map[string]any{"id": src.ref.Id, "status": status, "message": upstreamDetail(err)})}
}
