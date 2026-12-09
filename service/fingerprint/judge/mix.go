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

package judge

import (
	"maps"
	"math"
	"slices"

	"github.com/QuantumNous/new-api/service/fingerprint/stats"
)

// MixInput is the input of EstimateMix: the audit's KBF observations of
// both rounds, R0 the rate at which the honest reference's answers disagree
// with the reference values (measured on its fresh passes at registration)
// and G1 that rate for the substitute (measured on its substitution
// passes).
type MixInput struct {
	Obs []KBFObs `json:"obs"`
	R0  float64  `json:"r0"`
	G1  float64  `json:"g1"`
}

// MixResult is the substitution-rate estimate ε̂ with its block-bootstrap
// interval [Lo, Hi] at MixConf. RBar is the observed disagreement rate over
// the N valid answers, which belong to Blocks items (the bootstrap blocks).
// Valid is false, with Reason set, when the estimate or its interval cannot
// be computed; Eps keeps the point estimate when only the interval failed,
// and every other unavailable value is 0.
type MixResult struct {
	Eps    float64 `json:"eps"`
	Lo     float64 `json:"lo"`
	Hi     float64 `json:"hi"`
	RBar   float64 `json:"r_bar"`
	N      int     `json:"n"`
	Blocks int     `json:"blocks"`
	Valid  bool    `json:"valid"`
	Reason string  `json:"reason,omitempty"`
}

// EstimateMix estimates the share of substituted requests from the
// per-answer disagreement rate (spec §9.6 counts items
// that disagree in both rounds, which under per-request routing happens
// only when both of an item's requests reach the substitute, so that
// estimator measures about ε², not ε):
//
//   - r̄ is the share of the valid answers of both KBF rounds (the first
//     observation of an item in a round counts) that disagree with the
//     reference value;
//   - ε̂ = clip[0,1]((r̄ − R0)/(G1 − R0)): when each request reaches the
//     substitute with probability ε, E[r̄] = (1 − ε)·R0 + ε·G1, so the
//     unclipped estimate is unbiased;
//   - the interval is a percentile bootstrap with MixBootstrapB replicates
//     that resamples whole items, both rounds of an item together: the two answers to one item share how hard the item is
//     for whichever model answers, so resampling single answers or requests
//     would make the interval too narrow when disagreement is
//     item-specific. The blocks are ordered by item id, so the result is
//     deterministic for a given r state (r must not be nil; a seeded
//     stats.NewSeededRand makes runs reproducible).
//
// The interval assumes that the audit's requests are not sticky-routed:
// the scheduler sends them in random order, spread over time and
// connections, so the backend that answered one request says nothing about
// the next. No bootstrap over one audit can recover the coverage when runs
// of consecutive requests share a backend (the few independent routing
// decisions are all there is to resample); the calibration reports the
// coverage under such sticky routing as a separate variant.
//
// It needs at least one valid answer, R0 and G1 in [0, 1] with G1 > R0, and
// two items for the interval.
func EstimateMix(in MixInput, th Thresholds, r stats.Rand) MixResult {
	var result MixResult
	type answerKey struct {
		item  string
		round int
	}
	seen := map[answerKey]bool{}
	blocks := map[string][]float64{}
	disagree := 0
	for _, o := range in.Obs {
		key := answerKey{o.ItemID, o.Round}
		if (o.Round != KBFFirstRound && o.Round != KBFSecondRound) || seen[key] {
			continue
		}
		seen[key] = true
		if !o.Valid {
			continue
		}
		v := 0.0
		if !o.Match {
			v = 1
			disagree++
		}
		blocks[o.ItemID] = append(blocks[o.ItemID], v)
		result.N++
	}
	if result.N == 0 {
		result.Reason = "no_answers"
		return result
	}
	result.RBar = float64(disagree) / float64(result.N)
	result.Blocks = len(blocks)
	if !validProbability(in.R0) || !validProbability(in.G1) || in.G1 <= in.R0 {
		result.Reason = "invalid_reference_rates"
		return result
	}
	result.Eps = stats.MixEstimate(result.RBar, in.R0, in.G1)
	if len(blocks) < 2 {
		result.Reason = "too_few_blocks"
		return result
	}
	ordered := make([][]float64, 0, len(blocks))
	for _, id := range slices.Sorted(maps.Keys(blocks)) {
		ordered = append(ordered, blocks[id])
	}
	lo, hi := stats.BlockBootstrap(ordered, func(sample []float64) float64 {
		var sum float64
		for _, v := range sample {
			sum += v
		}
		return stats.MixEstimate(sum/float64(len(sample)), in.R0, in.G1)
	}, th.MixBootstrapB, th.MixConf, r)
	if math.IsNaN(lo) || math.IsNaN(hi) {
		result.Reason = "bootstrap_failed"
		return result
	}
	result.Lo, result.Hi, result.Valid = lo, hi, true
	return result
}
