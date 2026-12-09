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
	"cmp"
	"math"
	"slices"
)

// invalidProbability reports whether p is NaN or outside [0, 1].
func invalidProbability(p float64) bool {
	return math.IsNaN(p) || p < 0 || p > 1
}

// compensatedSum accumulates float64 values with Neumaier's variant of
// Kahan summation, so the error stays near one ulp of the total even when
// large terms cancel.
type compensatedSum struct{ sum, comp float64 }

func (s *compensatedSum) add(x float64) {
	t := s.sum + x
	if math.Abs(s.sum) >= math.Abs(x) {
		s.comp += (s.sum - t) + x
	} else {
		s.comp += (x - t) + s.sum
	}
	s.sum = t
}

// value returns the compensated total; an infinite or NaN running sum is
// returned as is, because the compensation term is meaningless then.
func (s *compensatedSum) value() float64 {
	if math.IsInf(s.sum, 0) || math.IsNaN(s.sum) {
		return s.sum
	}
	return s.sum + s.comp
}

// ChiSquareResult is the outcome of PearsonChiSquare2xC.
type ChiSquareResult struct {
	Stat float64 `json:"stat"`
	DF   int     `json:"df"`
	P    float64 `json:"p"`
	// Merged lists, in ascending order, the indices of the categories that
	// were folded into the last ("other") column. It is never nil.
	Merged []int `json:"merged"`
}

// PearsonChiSquare2xC runs Pearson's chi-square test of homogeneity (no
// continuity correction) on the 2×C table whose rows are the reference
// counts ref and the observed counts obs; column c holds category c and,
// by contract, the last column is the "other" category.
//
// Before the test, every category c other than the last whose expected
// count in either row, min(R_ref, R_obs)·(ref[c]+obs[c])/N, is below
// minExpected is folded into "other", and so is every empty category. If
// "other" itself is still non-empty with an expected count below
// minExpected, the remaining category with the smallest total (the highest
// index on ties) is folded into it as well, so every tested cell meets the
// threshold. An empty "other" column is left out. With C columns left the
// statistic is Σ_c (ref_c·R_obs − obs_c·R_ref)² / (t_c·R_ref·R_obs), DF = C − 1
// and P = ChiSquareSF(Stat, DF).
//
// Edge cases: fewer than 2 columns after merging, or a row whose total is 0
// → Stat 0, DF 0, P 1. Rows of different lengths or a negative count →
// P NaN, DF 0. A NaN or non-positive minExpected disables merging (empty
// categories are still folded).
func PearsonChiSquare2xC(ref, obs []int, minExpected float64) ChiSquareResult {
	result := ChiSquareResult{P: 1, Merged: []int{}}
	if len(ref) != len(obs) {
		result.P = math.NaN()
		return result
	}
	var refTotal, obsTotal int
	for i := range ref {
		if ref[i] < 0 || obs[i] < 0 {
			result.P = math.NaN()
			return result
		}
		refTotal += ref[i]
		obsTotal += obs[i]
	}
	if len(ref) < 2 || refTotal == 0 || obsTotal == 0 {
		return result
	}
	n := float64(refTotal) + float64(obsTotal)
	minRow := float64(min(refTotal, obsTotal))
	last := len(ref) - 1
	otherRef, otherObs := ref[last], obs[last]
	kept := make([]int, 0, last)
	for c := range last {
		total := ref[c] + obs[c]
		if total == 0 || minRow*float64(total)/n < minExpected {
			result.Merged = append(result.Merged, c)
			otherRef += ref[c]
			otherObs += obs[c]
			continue
		}
		kept = append(kept, c)
	}
	otherTotal := otherRef + otherObs
	if otherTotal > 0 && minRow*float64(otherTotal)/n < minExpected && len(kept) > 0 {
		smallest := 0
		for i, c := range kept {
			if ref[c]+obs[c] <= ref[kept[smallest]]+obs[kept[smallest]] {
				smallest = i
			}
		}
		c := kept[smallest]
		kept = slices.Delete(kept, smallest, smallest+1)
		result.Merged = append(result.Merged, c)
		slices.Sort(result.Merged)
		otherRef += ref[c]
		otherObs += obs[c]
		otherTotal += ref[c] + obs[c]
	}
	columns := len(kept)
	if otherTotal > 0 {
		columns++
	}
	if columns < 2 {
		return result
	}
	r1, r2 := float64(refTotal), float64(obsTotal)
	var stat float64
	for _, c := range kept {
		d := float64(ref[c])*r2 - float64(obs[c])*r1
		stat += d * d / (float64(ref[c]+obs[c]) * r1 * r2)
	}
	if otherTotal > 0 {
		d := float64(otherRef)*r2 - float64(otherObs)*r1
		stat += d * d / (float64(otherTotal) * r1 * r2)
	}
	result.Stat = stat
	result.DF = columns - 1
	result.P = ChiSquareSF(stat, result.DF)
	return result
}

// GTestResult is the outcome of GTestHomogeneityPooled.
type GTestResult struct {
	G  float64 `json:"g"`
	DF int     `json:"df"`
	P  float64 `json:"p"`
	// X and Y hold the pooled counts of the two rows, one entry per group in
	// bucket order. They are never nil.
	X []int `json:"x"`
	Y []int `json:"y"`
}

// GTestHomogeneityPooled runs the likelihood-ratio (G) test of homogeneity on
// the 2×B table whose rows are the histogram counts x (the current window)
// and y (the reference window), after pooling adjacent buckets.
//
// Pooling walks the buckets from left to right and accumulates them into a
// group until the group's expected count in row x, n_x·(Σx_g + Σy_g)/N with
// N = n_x + n_y, reaches minExpected; the group is then closed and the next
// one starts. Buckets left over after the last closed group join it (or form
// the only group when none was closed). Groups whose total is 0 are dropped.
// A NaN or non-positive minExpected closes every bucket as its own group.
//
// With G groups left, G = 2 Σ_g Σ_row O·ln(O/E), E = n_row·t_g/N (cells with
// O = 0 contribute 0), DF = G − 1 and P = ChiSquareSF(G, DF). G equals 2N
// times the Jensen–Shannon divergence in nats of the two row distributions
// weighted by n_x/N and n_y/N.
//
// Edge cases: rows of different lengths or a negative count → P NaN, DF 0,
// empty X and Y. A row total of 0 or fewer than 2 groups → G 0, DF 0, P 1.
func GTestHomogeneityPooled(x, y []int, minExpected float64) GTestResult {
	result := GTestResult{P: 1, X: []int{}, Y: []int{}}
	if len(x) != len(y) {
		result.P = math.NaN()
		return result
	}
	var nx, ny int
	for i := range x {
		if x[i] < 0 || y[i] < 0 {
			result.P = math.NaN()
			return result
		}
		nx += x[i]
		ny += y[i]
	}
	if nx == 0 || ny == 0 {
		return result
	}
	n := float64(nx) + float64(ny)
	poolEach := math.IsNaN(minExpected) || minExpected <= 0
	var accX, accY int
	for i := range x {
		accX += x[i]
		accY += y[i]
		if poolEach || float64(nx)*float64(accX+accY)/n >= minExpected {
			if accX+accY > 0 {
				result.X = append(result.X, accX)
				result.Y = append(result.Y, accY)
			}
			accX, accY = 0, 0
		}
	}
	if accX+accY > 0 {
		if last := len(result.X) - 1; last >= 0 {
			result.X[last] += accX
			result.Y[last] += accY
		} else {
			result.X = append(result.X, accX)
			result.Y = append(result.Y, accY)
		}
	}
	if len(result.X) < 2 {
		return result
	}
	cell := func(o, row, total float64) float64 {
		if o == 0 {
			return 0
		}
		return o * math.Log(o*n/(row*total))
	}
	var g compensatedSum
	for i := range result.X {
		t := float64(result.X[i] + result.Y[i])
		g.add(cell(float64(result.X[i]), float64(nx), t))
		g.add(cell(float64(result.Y[i]), float64(ny), t))
	}
	result.G = max(2*g.value(), 0)
	result.DF = len(result.X) - 1
	result.P = ChiSquareSF(result.G, result.DF)
	return result
}

// JensenShannonBits returns the Jensen–Shannon divergence in bits, with equal
// weights, between the distributions x/Σx and y/Σy:
// JS = ½ Σ p·log2(p/m) + ½ Σ q·log2(q/m), m = (p + q)/2. It lies in [0, 1].
//
// Edge cases: rows of different lengths, a negative count, or a row whose
// total is 0 → NaN.
func JensenShannonBits(x, y []int) float64 {
	if len(x) != len(y) {
		return math.NaN()
	}
	var nx, ny int
	for i := range x {
		if x[i] < 0 || y[i] < 0 {
			return math.NaN()
		}
		nx += x[i]
		ny += y[i]
	}
	if nx == 0 || ny == 0 {
		return math.NaN()
	}
	var js compensatedSum
	for i := range x {
		p := float64(x[i]) / float64(nx)
		q := float64(y[i]) / float64(ny)
		m := (p + q) / 2
		if p > 0 {
			js.add(p * math.Log2(p/m) / 2)
		}
		if q > 0 {
			js.add(q * math.Log2(q/m) / 2)
		}
	}
	return min(max(js.value(), 0), 1)
}

// PermutationTieTolerance is the relative tolerance below which a drawn
// statistic of PermutationChiSquare2xC counts as equal to the observed one,
// so that rounding never turns a tie into a smaller value.
const PermutationTieTolerance = 1e-12

// PermutationChiSquare2xC tests the homogeneity of the 2×C table whose rows
// are the reference counts ref and the observed counts obs with Pearson's
// statistic and a Monte Carlo permutation p-value conditional on both
// margins. Unlike PearsonChiSquare2xC it needs no merging of sparse
// categories and is valid at any sample size, so a handful of observed
// answers against a large reference row can still be tested.
//
// Columns whose total is 0 are dropped and the others keep their order.
// Stat is Pearson's X² = Σ_c (t_c·R_obs − obs_c·N)² / (t_c·R_ref·R_obs) over
// them, where t_c is the column total, R_ref and R_obs the row totals and
// N = R_ref + R_obs; every column term is non-negative, so there is no
// cancellation. DF is the number of non-empty columns minus 1 (it is
// informative only; the p-value does not use it) and Merged is empty.
//
// The null distribution keeps the column totals and R_obs: each of the B
// draws takes R_obs of the N pooled answers without replacement (a
// multivariate hypergeometric draw) as the observed row, leaves the rest as
// the reference row and computes X²_b. P = (1 + #{b : X²_b ≥
// X²_obs·(1 − PermutationTieTolerance)}) / (B + 1), which is a valid
// p-value: under the null hypothesis P(P ≤ u) ≤ u for every u.
//
// The draws are reproducible from r's state. The pooled answers are an
// array holding, column after column in table order, t_c copies of the
// column's index. Draw b runs the first R_obs steps of a Fisher–Yates
// shuffle on that array as draw b−1 left it (step i swaps positions i and
// i + r.IntN(N − i)) and its observed row counts the column indices at
// positions 0 … R_obs−1. Every draw makes exactly R_obs calls of r.IntN.
//
// Edge cases: rows of different lengths, a negative count, B < 1 or a nil
// r → P NaN, DF 0. A row total of 0 or fewer than 2 non-empty columns →
// Stat 0, DF 0, P 1, and r is not used.
func PermutationChiSquare2xC(ref, obs []int, B int, r Rand) ChiSquareResult {
	result := ChiSquareResult{P: 1, Merged: []int{}}
	if len(ref) != len(obs) || B < 1 || r == nil {
		result.P = math.NaN()
		return result
	}
	var refTotal, obsTotal int
	var totals, observed []int
	for i := range ref {
		if ref[i] < 0 || obs[i] < 0 {
			result.P = math.NaN()
			return result
		}
		refTotal += ref[i]
		obsTotal += obs[i]
		if total := ref[i] + obs[i]; total > 0 {
			totals = append(totals, total)
			observed = append(observed, obs[i])
		}
	}
	if refTotal == 0 || obsTotal == 0 || len(totals) < 2 {
		return result
	}
	n := refTotal + obsTotal
	scale := float64(refTotal) * float64(obsTotal)
	// terms[c][k] is column c's term of X²·R_ref·R_obs when the observed row
	// holds k of its answers. The observed and every drawn statistic add
	// these terms in column order, so equal tables give equal values.
	terms := make([][]float64, len(totals))
	pool := make([]int, 0, n)
	for c, total := range totals {
		terms[c] = make([]float64, min(total, obsTotal)+1)
		for k := range terms[c] {
			d := float64(total*obsTotal - k*n)
			terms[c][k] = d * d / float64(total)
		}
		for range total {
			pool = append(pool, c)
		}
	}
	var sum float64
	for c, k := range observed {
		sum += terms[c][k]
	}
	result.Stat = sum / scale
	result.DF = len(totals) - 1
	threshold := result.Stat * (1 - PermutationTieTolerance)
	drawn := make([]int, len(totals))
	atLeast := 0
	for range B {
		for i := range obsTotal {
			j := i + r.IntN(n-i)
			pool[i], pool[j] = pool[j], pool[i]
			drawn[pool[i]]++
		}
		sum = 0
		for c, k := range drawn {
			sum += terms[c][k]
			drawn[c] = 0
		}
		if sum/scale >= threshold {
			atLeast++
		}
	}
	result.P = float64(1+atLeast) / float64(B+1)
	return result
}

// CauchyCombine combines p-values with the Cauchy combination test (equal
// weights): each p is clipped into [clip, 1−clip], T = mean(tan(π(½ − p))),
// and the combined p-value is ½ − arctan(T)/π. The test stays
// approximately valid under arbitrary dependence between the inputs. It is
// CauchyCombineClipped(ps, clip, 1−clip), with the same edge cases for
// clip NaN or outside [0, ½).
func CauchyCombine(ps []float64, clip float64) float64 {
	if math.IsNaN(clip) || clip < 0 || clip >= 0.5 {
		return math.NaN()
	}
	return CauchyCombineClipped(ps, clip, 1-clip)
}

// CauchyCombineClipped is the truncated Cauchy combination test: each p is
// first clipped into [lo, hi], T = mean(tan(π(½ − p))) and the combined
// p-value is ½ − arctan(T)/π.
//
// The upper bound hi < 1 is the truncation: a p-value near 1 (for example
// p = 1 from a layer that saw no disagreement at all) would otherwise give a
// tan term near −1/(π(1−p)), about −3.2e14 at p = 1 − 1e-15, which cancels
// any strong evidence of the other inputs. With hi = 0.99 an input
// contributes at least tan(−0.49π) ≈ −31.8. Raising inputs above hi to hi
// makes the test slightly anti-conservative (each truncated input moves its
// term up by at most that amount), which the calibration report measures.
//
// tan(π(½ − p)) is evaluated as cot(πp) for p < ¼ and −cot(π(1−p)) for
// p > ¾ (both arguments exact), and the result for T > 0 as arctan(1/T)/π,
// which equals ½ − arctan(T)/π without its cancellation; for T > 1e15 it is
// 1/(πT) to double precision. The mean uses compensated summation, but when
// huge terms of opposite sign (p near 0 and near 1) nearly cancel, the
// result can only be accurate to about one ulp of the largest term.
//
// Edge cases: empty ps, any p NaN or outside [0, 1], lo NaN or outside
// [0, ½), or hi NaN or outside (½, 1] → NaN. With lo = 0 a p of exactly 0
// gives 0, and with lo = 0 and hi = 1 inputs holding both 0 and 1 give NaN.
func CauchyCombineClipped(ps []float64, lo, hi float64) float64 {
	if len(ps) == 0 || !(lo >= 0 && lo < 0.5) || !(hi > 0.5 && hi <= 1) {
		return math.NaN()
	}
	count := float64(len(ps))
	var sum compensatedSum
	for _, p := range ps {
		if invalidProbability(p) {
			return math.NaN()
		}
		p = min(max(p, lo), hi)
		var t float64
		switch {
		case p < 0.25:
			t = 1 / math.Tan(math.Pi*p)
		case p <= 0.75:
			t = math.Tan(math.Pi * (0.5 - p))
		default:
			t = -1 / math.Tan(math.Pi*(1-p))
		}
		sum.add(t / count)
	}
	mean := sum.value()
	if mean > 0 {
		return math.Atan(1/mean) / math.Pi
	}
	return 0.5 - math.Atan(mean)/math.Pi
}

// FisherCombine combines independent p-values with Fisher's method:
// X = −2·Σ ln pᵢ and the combined p-value is ChiSquareSF(X, 2k) for k inputs.
//
// Edge cases: empty ps or any p NaN or outside [0, 1] → NaN; any p = 0 → 0;
// all p = 1 → 1.
func FisherCombine(ps []float64) float64 {
	if len(ps) == 0 {
		return math.NaN()
	}
	var half compensatedSum // X/2
	for _, p := range ps {
		if invalidProbability(p) {
			return math.NaN()
		}
		half.add(-math.Log(p))
	}
	return ChiSquareSF(2*half.value(), 2*len(ps))
}

// LineupP returns the LINEUP p-value from the rank variables u₁…u_k of the
// audited turns: X = −2·Σ ln uᵢ and p = ChiSquareSF(X, 2k). Under the honest
// hypothesis each uᵢ is uniform on (0, 1), so X ~ χ²(2k); this is Fisher's
// method applied to the uᵢ, with the same edge cases as FisherCombine.
func LineupP(us []float64) float64 {
	return FisherCombine(us)
}

// BenjaminiHochberg applies the Benjamini–Hochberg step-up procedure at
// false discovery rate q. adjusted[i] is the BH-adjusted p-value
// min(1, min_{j: rank j ≥ rank i} m·p₍ⱼ₎/j) and reject[i] is
// adjusted[i] ≤ q, which is equivalent to the step-up rule
// p₍ᵢ₎ ≤ i·q/m for the largest such i. Both slices are in input order; ties
// share one adjusted value.
//
// Entries that are NaN or outside [0, 1] count towards m as p = 1 (the
// conservative choice), are never rejected and get adjusted = NaN. A NaN q
// rejects nothing. Empty input → empty (non-nil) slices.
func BenjaminiHochberg(ps []float64, q float64) (reject []bool, adjusted []float64) {
	m := len(ps)
	reject = make([]bool, m)
	adjusted = make([]float64, m)
	values := make([]float64, m)
	order := make([]int, m)
	for i, p := range ps {
		values[i] = p
		if invalidProbability(p) {
			values[i] = 1
		}
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int { return cmp.Compare(values[i], values[j]) })
	running := 1.0
	for rank := m; rank >= 1; rank-- {
		i := order[rank-1]
		running = min(running, values[i]*float64(m)/float64(rank))
		adjusted[i] = running
	}
	for i, p := range ps {
		if invalidProbability(p) {
			adjusted[i] = math.NaN()
			continue
		}
		reject[i] = adjusted[i] <= q
	}
	return reject, adjusted
}

// EValueFromP converts a p-value into an e-value with the calibrator
// e = κ·p^(κ−1), 0 < κ ≤ 1 (spec: κ = 0.5). p is clipped up to 1e-300 so
// that p = 0 gives a large finite e-value.
//
// Edge cases: p NaN or outside [0, 1], or κ NaN or outside (0, 1] → NaN.
func EValueFromP(p, kappa float64) float64 {
	if invalidProbability(p) || !(kappa > 0 && kappa <= 1) {
		return math.NaN()
	}
	return kappa * math.Pow(max(p, 1e-300), kappa-1)
}

// MonitorUpdate returns the next value of the e-value monitor,
// M_n = max(1, M_{n−1})·e_n; start the monitor from prev = 0 or 1.
//
// This is an e-CUSUM change detector, not a test martingale: under the
// honest hypothesis (every e-value has mean ≤ 1) the expected number of
// updates before M first reaches 1/α is at least 1/α, but the probability
// of an alarm within a fixed number of updates is not bounded by α (with
// κ = ½ and 1/α = 100, uniform p-values alarm after about 1,300 updates on
// average and within 200 updates about 14% of the time).
//
// Edge cases: any NaN or a negative e → NaN.
func MonitorUpdate(prev, e float64) float64 {
	if math.IsNaN(prev) || math.IsNaN(e) || e < 0 {
		return math.NaN()
	}
	return max(1, prev) * e
}

// Softmax returns exp(xᵢ − max x) / Σⱼ exp(xⱼ − max x), a numerically
// stable softmax, as a new slice.
//
// Edge cases: empty input → empty (non-nil) slice; any NaN, or every entry
// −Inf → all NaN; entries equal to +Inf share the whole mass equally.
func Softmax(logits []float64) []float64 {
	out := make([]float64, len(logits))
	if len(logits) == 0 {
		return out
	}
	top := math.Inf(-1)
	for _, v := range logits {
		if math.IsNaN(v) {
			top = math.NaN()
			break
		}
		top = max(top, v)
	}
	if math.IsNaN(top) || math.IsInf(top, -1) {
		for i := range out {
			out[i] = math.NaN()
		}
		return out
	}
	if math.IsInf(top, 1) {
		var count float64
		for _, v := range logits {
			if math.IsInf(v, 1) {
				count++
			}
		}
		for i, v := range logits {
			if math.IsInf(v, 1) {
				out[i] = 1 / count
			}
		}
		return out
	}
	var sum float64
	for i, v := range logits {
		out[i] = math.Exp(v - top)
		sum += out[i]
	}
	for i := range out {
		out[i] /= sum
	}
	return out
}

// MultinomialLogLik returns the multinomial log-likelihood of counts under
// category probabilities estimated from refCounts with additive (Laplace)
// smoothing: pᵢ = (refᵢ + α)/(Σref + C·α). It is the full log-pmf,
// log(N!/Πcᵢ!) + Σ cᵢ·log pᵢ; the multinomial coefficient does not depend on
// the reference, so it cancels when the values of several references are
// turned into a posterior with Softmax.
//
// Edge cases: slices of different lengths, a negative count, or α NaN,
// negative or infinite → NaN; no categories → 0; Σref + C·α = 0 → NaN; a
// zero probability (α = 0) with a positive count → −Inf.
func MultinomialLogLik(counts []int, refCounts []int, alpha float64) float64 {
	if len(counts) != len(refCounts) || math.IsNaN(alpha) || alpha < 0 || math.IsInf(alpha, 1) {
		return math.NaN()
	}
	var total, refTotal int
	for i := range counts {
		if counts[i] < 0 || refCounts[i] < 0 {
			return math.NaN()
		}
		total += counts[i]
		refTotal += refCounts[i]
	}
	if len(counts) == 0 {
		return 0
	}
	denom := float64(refTotal) + float64(len(counts))*alpha
	if denom <= 0 {
		return math.NaN()
	}
	var ll compensatedSum
	ll.add(LogGamma(float64(total) + 1))
	for i, c := range counts {
		if c == 0 {
			continue
		}
		ll.add(-LogGamma(float64(c) + 1))
		ll.add(float64(c) * math.Log((float64(refCounts[i])+alpha)/denom))
	}
	return ll.value()
}

// MixEstimate returns the substitution-rate estimate
// ε̂ = clip[0,1]((r̄ − r₀)/(g₁ − r₀)), where r̄ is the observed rate of answers
// that disagree with the reference, r₀ that rate under the honest
// hypothesis and g₁ its rate under full substitution. When each request is
// answered by the substitute with probability ε, independently, the
// expected rate is (1 − ε)·r₀ + ε·g₁, so the unclipped estimate is unbiased
// for ε.
//
// Edge cases: any NaN or g₁ ≤ r₀ → NaN.
func MixEstimate(rbar, r0, g1 float64) float64 {
	if math.IsNaN(rbar) || math.IsNaN(r0) || math.IsNaN(g1) || g1 <= r0 {
		return math.NaN()
	}
	return min(max((rbar-r0)/(g1-r0), 0), 1)
}
