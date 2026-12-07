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

// Package stats holds the pure statistics of the model fingerprint audit:
// special functions, binomial tests, chi-square tests (asymptotic and Monte
// Carlo permutation), p-value combination, multiple-testing control,
// e-values and the block bootstrap.
//
// The package uses only the standard library, keeps no state and never
// panics on edge input: undefined results are NaN and the remaining edge
// cases return the value documented on each function. Probabilities outside
// [0, 1] are treated as invalid input.
//
// The special functions were validated against 40-digit arbitrary-precision
// references: for the parameter sizes of an audit (shapes, trial counts and
// degrees of freedom up to a few thousand) the relative error is about 1e-13
// or less, the largest values occurring in tails near 1e-300; RegIncBeta
// documents how it grows for much larger shapes. Inputs are taken as the exact
// binary values they hold: for example the complement of a confidence level
// conf ≥ 0.5 is 1−conf computed exactly. Every series and continued
// fraction is bounded, so parameters beyond about 1e9 may give NaN instead
// of a value.
package stats

import "math"

const (
	// lnSqrt2Pi is log(√(2π)).
	lnSqrt2Pi = 0.91893853320467274178032973640561763986139747363778
	// seriesTolerance and cfTolerance stop the power series and the
	// continued fractions once the next correction is below about one ulp.
	seriesTolerance = 1e-17
	cfTolerance     = 3e-16
	// maxSpecialIterations bounds every series and continued fraction. The
	// iteration count grows like √(a+b) for the beta function and √a for the
	// gamma function, so the bound is only reached for parameters beyond
	// 1e9; the functions then return NaN rather than a partially converged
	// value.
	maxSpecialIterations = 200000
	// lentzTiny replaces a zero denominator in the modified Lentz method.
	lentzTiny = 1e-300
)

// LogGamma returns log|Γ(x)|; the sign of Γ(x) is discarded. It is
// math.Lgamma: +Inf at zero, at the negative integers, at +Inf and on
// overflow (|x| ≳ 2.5e305); −Inf at −Inf; NaN for NaN.
func LogGamma(x float64) float64 {
	v, _ := math.Lgamma(x)
	return v
}

// stirlingCorrection returns log Γ(x) − [(x−½)·log x − x + log √(2π)], the
// remainder of Stirling's formula, for x ≥ 10. It sums the asymptotic series
// Σ B₂ₖ / (2k(2k−1)·x^(2k−1)) for k = 1..8; the truncation error is below
// 2e-18 at x = 10 and falls quickly with x.
func stirlingCorrection(x float64) float64 {
	const (
		c1 = 1.0 / 12
		c2 = -1.0 / 360
		c3 = 1.0 / 1260
		c4 = -1.0 / 1680
		c5 = 1.0 / 1188
		c6 = -691.0 / 360360
		c7 = 1.0 / 156
		c8 = -3617.0 / 122400
	)
	r := 1 / x
	r2 := r * r
	return r * (c1 + r2*(c2+r2*(c3+r2*(c4+r2*(c5+r2*(c6+r2*(c7+r2*c8)))))))
}

// gammaFront returns x^a·e^(−x) / Γ(a) for a > 0 and 0 < x < +Inf, the
// common factor of the incomplete gamma series and continued fraction.
//
// For a ≥ 10 the exponent is written around x = a as
// a·log(x/a) − (x − a) + ½·log(a/2π) − stirlingCorrection(a), which has no
// large cancelling terms; the plain form a·log x − x − log Γ(a) loses about
// |x| + log Γ(a) ulps there. With d = (x − a)/a, the first two terms are
// a·(log1p(d) − d) for |d| ≤ ½, where the rounding of d cancels to first
// order, and a·log1p(d) − (x − a) or a·log(x/a) − (x − a) farther out, where
// x − a is exact and 1 + d would lose the precision of a small x/a.
func gammaFront(a, x float64) float64 {
	if a < 10 {
		return math.Exp(a*math.Log(x) - x - LogGamma(a))
	}
	d := (x - a) / a
	var e float64
	switch {
	case math.Abs(d) <= 0.5:
		e = a * (math.Log1p(d) - d)
	case d > 0:
		e = a*math.Log1p(d) - (x - a)
	default:
		e = a*math.Log(x/a) - (x - a)
	}
	return math.Exp(e + 0.5*math.Log(a) - lnSqrt2Pi - stirlingCorrection(a))
}

// incGamma returns the regularized incomplete gamma functions P(a, x) and
// Q(a, x) = 1 − P(a, x) for a > 0 and 0 < x < +Inf. P comes from the power
// series when x ≤ max(1, a) and Q from the Legendre continued fraction
// (DLMF 8.9.2, modified Lentz method) otherwise; the other one is the
// complement. A complement P is then always above about ½, and a complement
// Q is above 0.15 for every a ≥ ½ (all chi-square df ≥ 1), so both keep
// full relative precision there; for a < ½ and x ≤ 1, Q = 1 − P loses about
// log10(1/Q) digits. A series or fraction that does not converge yields NaN.
func incGamma(a, x float64) (p, q float64) {
	front := gammaFront(a, x)
	if x <= 1 || x <= a {
		// P = x^a e^−x / Γ(a+1) · Σₙ xⁿ / ((a+1)(a+2)…(a+n)).
		sum, term := 1.0, 1.0
		for n := 1; n <= maxSpecialIterations; n++ {
			term *= x / (a + float64(n))
			sum += term
			if term <= sum*seriesTolerance {
				p = front * sum / a
				return p, 1 - p
			}
		}
		return math.NaN(), math.NaN()
	}
	// Γ(a,x)/Γ(a) = front / (b₀ + a₁/(b₁ + a₂/(b₂ + …))) with
	// b_j = x + 2j + 1 − a and a_j = −j(j − a).
	f := x + 1 - a
	if math.Abs(f) < lentzTiny {
		f = lentzTiny
	}
	c, d := f, 0.0
	for j := 1; j <= maxSpecialIterations; j++ {
		fj := float64(j)
		aj := -fj * (fj - a)
		bj := x + 2*fj + 1 - a
		d = bj + aj*d
		if math.Abs(d) < lentzTiny {
			d = lentzTiny
		}
		c = bj + aj/c
		if math.Abs(c) < lentzTiny {
			c = lentzTiny
		}
		d = 1 / d
		delta := c * d
		f *= delta
		if math.Abs(delta-1) <= cfTolerance {
			q = front / f
			return 1 - q, q
		}
	}
	return math.NaN(), math.NaN()
}

// RegGammaP returns the regularized lower incomplete gamma function
// P(a, x) = γ(a, x)/Γ(a), the CDF of a Gamma(a, 1) variable at x.
//
// Edge cases: a ≤ 0, a = +Inf or any NaN → NaN; x ≤ 0 → 0; x = +Inf → 1.
// When P is close to 1 it is computed as 1 − Q, so its complement should be
// taken from RegGammaQ rather than as 1 − RegGammaP.
func RegGammaP(a, x float64) float64 {
	switch {
	case math.IsNaN(a) || math.IsNaN(x) || !(a > 0) || math.IsInf(a, 1):
		return math.NaN()
	case x <= 0:
		return 0
	case math.IsInf(x, 1):
		return 1
	}
	p, _ := incGamma(a, x)
	return p
}

// RegGammaQ returns the regularized upper incomplete gamma function
// Q(a, x) = Γ(a, x)/Γ(a) = 1 − P(a, x), the survival function of a
// Gamma(a, 1) variable at x, with full relative precision in the upper tail.
//
// Edge cases: a ≤ 0, a = +Inf or any NaN → NaN; x ≤ 0 → 1; x = +Inf → 0.
func RegGammaQ(a, x float64) float64 {
	switch {
	case math.IsNaN(a) || math.IsNaN(x) || !(a > 0) || math.IsInf(a, 1):
		return math.NaN()
	case x <= 0:
		return 1
	case math.IsInf(x, 1):
		return 0
	}
	_, q := incGamma(a, x)
	return q
}

// ChiSquareSF returns P(X ≥ x) for X ~ χ²(df), i.e. RegGammaQ(df/2, x/2).
//
// Edge cases: df < 1 or x NaN → NaN; x ≤ 0 → 1; x = +Inf → 0.
func ChiSquareSF(x float64, df int) float64 {
	if df < 1 || math.IsNaN(x) {
		return math.NaN()
	}
	return RegGammaQ(float64(df)/2, x/2)
}
