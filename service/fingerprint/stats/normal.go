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

import "math"

// NormalQuantile returns Φ⁻¹(p), the p-quantile of the standard normal
// distribution.
//
// It starts from Acklam's rational approximation (relative error below
// 1.15e-9) and applies one Halley step on Φ(x) − p. The step evaluates
// Φ(x) − p as ½·erf(x/√2) − (p − ½) in the central region (both terms exact
// or accurate near p = ½) and as ½·erfc(−x/√2) − p in the tail, so the
// result has a relative error of a few ulps for p ≥ 1e-300; in the subnormal
// range it degrades with the precision of p itself. Values above ½ use
// Φ⁻¹(p) = −Φ⁻¹(1−p), where 1 − p is exact.
//
// Edge cases: p NaN or outside [0, 1] → NaN; p = 0 → −Inf; p = 1 → +Inf;
// p = ½ → 0.
func NormalQuantile(p float64) float64 {
	switch {
	case math.IsNaN(p) || p < 0 || p > 1:
		return math.NaN()
	case p == 0:
		return math.Inf(-1)
	case p == 1:
		return math.Inf(1)
	case p > 0.5:
		return -NormalQuantile(1 - p)
	}
	const (
		a1, a2, a3 = -3.969683028665376e+01, 2.209460984245205e+02, -2.759285104469687e+02
		a4, a5, a6 = 1.383577518672690e+02, -3.066479806614716e+01, 2.506628277459239e+00
		b1, b2, b3 = -5.447609879822406e+01, 1.615858368580409e+02, -1.556989798598866e+02
		b4, b5     = 6.680131188771972e+01, -1.328068155288572e+01
		c1, c2, c3 = -7.784894002430293e-03, -3.223964580411365e-01, -2.400758277161838e+00
		c4, c5, c6 = -2.549732539343734e+00, 4.374664141464968e+00, 2.938163982698783e+00
		d1, d2     = 7.784695709041462e-03, 3.224671290700398e-01
		d3, d4     = 2.445134137142996e+00, 3.754408661907416e+00
		tailBreak  = 0.02425
	)
	var x, e float64
	if p < tailBreak {
		s := math.Sqrt(-2 * math.Log(p))
		x = (((((c1*s+c2)*s+c3)*s+c4)*s+c5)*s + c6) / ((((d1*s+d2)*s+d3)*s+d4)*s + 1)
		e = 0.5*math.Erfc(-x/math.Sqrt2) - p
	} else {
		s := p - 0.5
		r := s * s
		x = (((((a1*r+a2)*r+a3)*r+a4)*r+a5)*r + a6) * s / (((((b1*r+b2)*r+b3)*r+b4)*r+b5)*r + 1)
		e = 0.5*math.Erf(x/math.Sqrt2) - s
	}
	if e == 0 {
		return x
	}
	// u = e/φ(x), formed in logs because φ(x) underflows in the far tail.
	u := math.Copysign(math.Exp(math.Log(math.Abs(e))+0.5*x*x+lnSqrt2Pi), e)
	return x - u/(1+0.5*x*u)
}

// Wilson returns the two-sided Wilson score interval for a binomial
// proportion after k successes in n trials, with z = Φ⁻¹(1 − (1−conf)/2):
// the roots of (1 + z²/n)·p² − (2p̂ + z²/n)·p + p̂² = 0 with p̂ = k/n.
//
// The bound nearer to 0 is computed from the product of the roots,
// p̂²/((1 + z²/n)·hi), instead of by subtraction, and the interval for
// k > n/2 is the mirror image of the one for n − k, so both bounds keep full
// relative precision.
//
// Edge cases: k == 0 → lo = 0; k == n → hi = 1; n == 0 → (0, 1); n < 0,
// k < 0, k > n, or conf NaN or outside (0, 1) → (NaN, NaN).
func Wilson(k, n int, conf float64) (lo, hi float64) {
	switch {
	case n < 0 || k < 0 || k > n || !(conf > 0 && conf < 1):
		return math.NaN(), math.NaN()
	case n == 0:
		return 0, 1
	}
	z := -NormalQuantile((1 - conf) / 2)
	mirrored := 2*k > n
	if mirrored {
		k = n - k
	}
	nf := float64(n)
	z2 := z * z
	ph := float64(k) / nf
	denom := 1 + z2/nf
	center := (ph + z2/(2*nf)) / denom
	half := z * math.Sqrt(ph*(1-ph)/nf+z2/(4*nf*nf)) / denom
	upper := center + half
	lo, hi = 0, min(upper, 1)
	if k > 0 {
		lo = ph * ph / (denom * upper)
	}
	if mirrored {
		return 1 - hi, 1 - lo
	}
	return lo, hi
}
