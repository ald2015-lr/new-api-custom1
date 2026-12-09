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

package stats

import (
	"math"
	"math/rand/v2"
	"slices"
)

// Rand is the randomness the package needs. *rand.Rand from math/rand/v2
// satisfies it; pass a seeded one (NewSeededRand) for reproducible results.
type Rand interface {
	Float64() float64
	IntN(n int) int
}

// SeedStreamXor is the constant NewSeededRand XORs into the seed to form
// the second PCG seed word.
const SeedStreamXor uint64 = 0x9E3779B97F4A7C15

// NewSeededRand returns a deterministic PCG generator for seed:
// rand.New(rand.NewPCG(seed, seed^SeedStreamXor)). The same seed always
// yields the same sequence on every platform and Go version that keeps the
// math/rand/v2 PCG algorithm.
func NewSeededRand(seed uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, seed^SeedStreamXor))
}

// BlockBootstrap returns the percentile bootstrap confidence interval of
// stat with resampling by whole blocks: each of the B replicates draws
// len(blocks) blocks uniformly with replacement (r.IntN(len(blocks)) per
// draw, replicate by replicate), concatenates them in draw order and
// evaluates stat on the concatenation. lo and hi are the type-7 quantiles
// (Quantile) of the B replicate values at α/2 and 1 − α/2, α = 1 − conf.
// Resampling whole blocks keeps the dependence inside a block (for example
// both answers to one KBF item) so the interval is not too narrow under
// clustered errors.
//
// stat receives a scratch slice that is overwritten after it returns; it
// must not keep or modify it. The result is deterministic for a given r
// state.
//
// Edge cases: no blocks, nil stat, nil r, B < 1, conf NaN or outside
// (0, 1), or any replicate value NaN → (NaN, NaN).
func BlockBootstrap(blocks [][]float64, stat func([]float64) float64, B int, conf float64, r Rand) (lo, hi float64) {
	if len(blocks) == 0 || stat == nil || r == nil || B < 1 || !(conf > 0 && conf < 1) {
		return math.NaN(), math.NaN()
	}
	longest := 0
	for _, block := range blocks {
		longest = max(longest, len(block))
	}
	sample := make([]float64, 0, longest*len(blocks))
	replicates := make([]float64, B)
	for i := range B {
		sample = sample[:0]
		for range len(blocks) {
			sample = append(sample, blocks[r.IntN(len(blocks))]...)
		}
		v := stat(sample)
		if math.IsNaN(v) {
			return math.NaN(), math.NaN()
		}
		replicates[i] = v
	}
	slices.Sort(replicates)
	tail := (1 - conf) / 2
	return Quantile(replicates, tail), Quantile(replicates, 1-tail)
}

// Quantile returns the q-quantile of an ascending slice with linear
// interpolation between order statistics (Hyndman–Fan type 7, the default
// of R and NumPy): with h = (n−1)·q, the value
// sorted[⌊h⌋] + (h − ⌊h⌋)·(sorted[⌊h⌋+1] − sorted[⌊h⌋]). The slice is not
// checked for order.
//
// Edge cases: empty slice, or q NaN or outside [0, 1] → NaN; an exact order
// statistic (including equal neighbours, so infinities) is returned without
// interpolation.
func Quantile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 || math.IsNaN(q) || q < 0 || q > 1 {
		return math.NaN()
	}
	h := float64(n-1) * q
	i := int(h)
	if i >= n-1 {
		return sorted[n-1]
	}
	frac := h - float64(i)
	below, above := sorted[i], sorted[i+1]
	if frac == 0 || below == above {
		return below
	}
	return below + frac*(above-below)
}
