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

// maxQuantileIterations bounds the safeguarded Newton iteration of
// betaQuantile. On 20,000 random shapes in [0.05, 1e5] with tail
// probabilities down to 1e-280 it never needed more than 14 steps; the
// bisection fallback alone needs about 70 to shrink the widest bracket to
// a few ulps.
const maxQuantileIterations = 300

// validBetaShape reports whether a and b are usable beta shape parameters.
func validBetaShape(a, b float64) bool {
	return a > 0 && b > 0 && !math.IsInf(a, 1) && !math.IsInf(b, 1)
}

// logBeta returns log B(a, b) for a, b > 0. For large arguments it uses
// Stirling's formula with explicit remainders instead of
// LogGamma(a)+LogGamma(b)−LogGamma(a+b), whose terms cancel and would lose
// about log Γ(a+b) ulps.
func logBeta(a, b float64) float64 {
	p, q := min(a, b), max(a, b)
	switch {
	case p >= 10:
		corr := stirlingCorrection(p) + stirlingCorrection(q) - stirlingCorrection(p+q)
		return -0.5*math.Log(q) + lnSqrt2Pi + corr + (p-0.5)*math.Log(p/(p+q)) + q*math.Log1p(-p/(p+q))
	case q >= 10:
		corr := stirlingCorrection(q) - stirlingCorrection(p+q)
		return LogGamma(p) + corr + p - p*math.Log(p+q) + (q-0.5)*math.Log1p(-p/(p+q))
	default:
		return LogGamma(p) + LogGamma(q) - LogGamma(p+q)
	}
}

// betaFront returns x^a·y^b / B(a, b) for 0 < x < 1 and y = 1 − x, the common
// factor of the incomplete beta function and its continued fraction. The
// caller passes y so that whichever of x and y is below ½ keeps its exact
// value; the logarithm of the other one is taken through log1p.
//
// For a, b ≥ 10 the exponent is written around x0 = a/(a+b) as
// a·log(x/x0) + b·log(y/y0) + ½·log(ab/(2π(a+b))) − (Stirling remainders),
// so no large terms cancel; both logarithms use the same t = (a+b)(x−x0),
// whose rounding error therefore cancels to first order near x0.
func betaFront(a, b, x, y float64) float64 {
	if min(a, b) >= 10 {
		t := x*b - y*a
		var la, lb float64
		if math.Abs(t) <= 0.5*a {
			la = a * math.Log1p(t/a)
		} else {
			la = a * math.Log(x*(a+b)/a)
		}
		if math.Abs(t) <= 0.5*b {
			lb = b * math.Log1p(-t/b)
		} else {
			lb = b * math.Log(y*(a+b)/b)
		}
		corr := stirlingCorrection(a) + stirlingCorrection(b) - stirlingCorrection(a+b)
		return math.Exp(la + lb + 0.5*math.Log(a/(a+b)*b) - lnSqrt2Pi - corr)
	}
	var lx, ly float64
	if x <= 0.5 {
		lx, ly = math.Log(x), math.Log1p(-x)
	} else {
		lx, ly = math.Log1p(-y), math.Log(y)
	}
	return math.Exp(a*lx + b*ly - logBeta(a, b))
}

// betaContinuedFraction evaluates F in I_x(a, b) = betaFront·F/a, with
// F = 1/(1 + d₁/(1 + d₂/(1 + …))) (DLMF 8.17.22), by the modified Lentz
// method. d₂ₘ = m(b−m)x / ((a+2m−1)(a+2m)) and
// d₂ₘ₊₁ = −(a+m)(a+b+m)x / ((a+2m)(a+2m+1)). It converges quickly for
// x < (a+1)/(a+b+2); for integer b the fraction terminates at d₂ᵦ = 0. The
// second result is false when the fraction did not converge.
//
// The first convergent 1 + d₁ = 1 − (a+b)x/(a+1) cancels badly near the
// switching point when a is large; it is evaluated in the equivalent form
// ((a+1)·y − (b−1)·x)/(a+1) from the exact y = 1 − x the caller holds, which
// is exact for b = 1 and loses only about b ulps otherwise.
func betaContinuedFraction(a, b, x, y float64) (float64, bool) {
	first := ((a+1)*y - (b-1)*x) / (a + 1)
	if math.Abs(first) < lentzTiny {
		first = lentzTiny
	}
	f, c, d := first, first, 1.0
	for j := 2; j <= maxSpecialIterations; j++ {
		m := float64(j / 2)
		var dj float64
		if j%2 == 0 {
			dj = m * (b - m) * x / ((a + 2*m - 1) * (a + 2*m))
		} else {
			dj = -(a + m) * (a + b + m) * x / ((a + 2*m) * (a + 2*m + 1))
		}
		d = 1 + dj*d
		if math.Abs(d) < lentzTiny {
			d = lentzTiny
		}
		c = 1 + dj/c
		if math.Abs(c) < lentzTiny {
			c = lentzTiny
		}
		d = 1 / d
		delta := c * d
		f *= delta
		if math.Abs(delta-1) <= cfTolerance {
			return 1 / f, true
		}
	}
	return math.NaN(), false
}

// betaTerminatingSum returns S with I_x(a, b) = betaFront(a, b, x, y)·S for
// an integer b ≥ 1. For integer b the continued fraction terminates and
// I_x(a, b) = x^a·Σ_{i<b} (a)ᵢ/i!·yⁱ; divided by the prefactor and summed
// from i = b−1 down, this is Σ_{j<b} v_j with v₀ = 1/((a+b−1)·y) and
// v_j = v_{j−1}·(b−j)/((a+b−1−j)·y). All terms are positive, so the sum has
// no cancellation, unlike the Lentz recurrence for the same finite fraction
// near the switching point; it costs b terms, so callers limit b.
func betaTerminatingSum(a, b, y float64) float64 {
	// b − 1 − j is an exact integer; adding it to a last keeps a small a
	// exact in the final factors, where a + b − 1 − j comes down to a.
	term := 1 / ((a + (b - 1)) * y)
	sum := term
	for j := 1.0; j < b; j++ {
		term *= (b - j) / ((a + (b - 1 - j)) * y)
		sum += term
	}
	return sum
}

// useTerminatingSum reports whether the directly computed tail whose
// terminating shape would be s (the other shape being other) is better
// summed with betaTerminatingSum than evaluated by the continued fraction.
// Measured against 40-digit references, the sum loses up to about s/4 ulps
// and the continued fraction about 0.3·max(s, other) ulps near the
// switching point, so the sum is used for integer s ≤ 30 and for integer
// s ≤ 1000 that is at most a quarter of the other shape.
func useTerminatingSum(s, other float64) bool {
	return s == math.Trunc(s) && s <= 1000 && (s <= 30 || 4*s <= other)
}

// incBeta returns lower = I_x(a, b), upper = 1 − I_x(a, b) = I_y(b, a) and
// front = x^a·y^b/B(a, b) for valid shapes, 0 < x < 1 and y = 1 − x. Below
// x = (a+1)/(a+b+2) lower is computed directly; above it, upper is, by the
// symmetry I_x(a, b) = 1 − I_y(b, a). The value computed directly keeps
// full relative precision; the other one is its complement. The direct
// value comes from betaTerminatingSum when the relevant shape (b below the
// switching point, a above it) is an integer that useTerminatingSum accepts
// — the case of binomial tails and Clopper–Pearson bounds with small k or
// n−k — and from the continued fraction otherwise. A fraction that does
// not converge yields NaN for lower and upper.
func incBeta(a, b, x, y float64) (lower, upper, front float64) {
	front = betaFront(a, b, x, y)
	if x < (a+1)/(a+b+2) {
		if useTerminatingSum(b, a) {
			lower = front * betaTerminatingSum(a, b, y)
			return lower, 1 - lower, front
		}
		cf, ok := betaContinuedFraction(a, b, x, y)
		if !ok {
			return math.NaN(), math.NaN(), front
		}
		lower = front * cf / a
		return lower, 1 - lower, front
	}
	if useTerminatingSum(a, b) {
		upper = front * betaTerminatingSum(b, a, x)
		return 1 - upper, upper, front
	}
	cf, ok := betaContinuedFraction(b, a, y, x)
	if !ok {
		return math.NaN(), math.NaN(), front
	}
	upper = front * cf / b
	return 1 - upper, upper, front
}

// RegIncBeta returns the regularized incomplete beta function
// I_x(a, b) = B(x; a, b)/B(a, b), the CDF of a Beta(a, b) variable at x.
//
// It uses the continued fraction (Lentz) with the symmetry switch
// I_x(a, b) = 1 − I_{1−x}(b, a) above x = (a+1)/(a+b+2), and a
// cancellation-free prefactor for large a and b. Small results keep full
// relative precision; results close to 1 have full absolute precision.
// Against 40-digit references the relative error of a value v is at most
// about 1e-13 + |log v|·2e-16 for shapes up to 1000 (the second term comes
// from forming x^a·y^b in logarithms and matters only for deep tails). For
// larger shapes it grows near the switching point: with integer shapes
// (binomial tails, Clopper–Pearson bounds) it stayed below 5e-13 for shapes
// up to 1e5; with a non-integer smaller shape it is about 8e-17·max(a, b)
// (8e-12 at 1e5).
//
// Edge cases: a ≤ 0, b ≤ 0, an infinite shape or any NaN → NaN; x ≤ 0 → 0;
// x ≥ 1 → 1 (CDF semantics).
func RegIncBeta(a, b, x float64) float64 {
	switch {
	case math.IsNaN(x) || !validBetaShape(a, b):
		return math.NaN()
	case x <= 0:
		return 0
	case x >= 1:
		return 1
	}
	lower, _, _ := incBeta(a, b, x, 1-x)
	return lower
}

// InvRegIncBeta returns the x in [0, 1] with I_x(a, b) = p, the p-quantile of
// a Beta(a, b) variable. The root is found by a safeguarded Newton iteration
// in log x (bisection in log x whenever a step leaves the bracket); it is
// accurate to a few ulps relative to x when x ≤ ½ and to a few ulps of
// 1 − x when x > ½ (the problem's own conditioning permitting).
//
// Edge cases: invalid shapes (see RegIncBeta), p NaN or outside [0, 1] →
// NaN; p = 0 → 0; p = 1 → 1. A quantile below the smallest positive float64
// is returned as 0.
func InvRegIncBeta(a, b, p float64) float64 {
	switch {
	case math.IsNaN(p) || p < 0 || p > 1 || !validBetaShape(a, b):
		return math.NaN()
	case p == 0:
		return 0
	case p == 1:
		return 1
	}
	return betaQuantile(a, b, p, 1-p)
}

// betaQuantile returns x with I_x(a, b) = p for valid shapes and 0 < p < 1,
// where q = 1 − p. Both are passed so that the smaller one can be exact:
// callers that know an upper-tail probability (such as α/2) pass it as q
// instead of rounding it through 1 − q.
//
// When the root lies above ½ the problem is mirrored to
// I_y(b, a) = q with y = 1 − x, so the iteration always runs on (0, ½] where
// log x is well conditioned. The equation matched is log I_x = log p when
// p ≤ q and log(1 − I_x) = log q otherwise, so the target never goes
// through a rounded complement.
func betaQuantile(a, b, p, q float64) float64 {
	medLower, medUpper, _ := incBeta(a, b, 0.5, 0.5)
	if math.IsNaN(medLower) {
		return math.NaN()
	}
	var rootBelowHalf bool
	if p <= q {
		rootBelowHalf = p <= medLower
	} else {
		rootBelowHalf = q >= medUpper
	}
	mirrored := !rootBelowHalf
	if mirrored {
		a, b, p, q = b, a, q, p
	}
	matchLower := p <= q

	// Starting point. For a, b > 1 the normal-based approximation of
	// Abramowitz & Stegun 26.5.22; otherwise the leading term of the tail
	// being matched: I_x ≈ x^a/(a·B(a,b)) for small x and
	// 1 − I_x ≈ y^b/(b·B(a,b)) for small y.
	var x float64
	switch {
	case a > 1 && b > 1:
		// z is the upper p-quantile of N(0, 1), taken from the exact one of
		// p and q.
		z := -NormalQuantile(p)
		if !matchLower {
			z = NormalQuantile(q)
		}
		lambda := (z*z - 3) / 6
		h := 2 / (1/(2*a-1) + 1/(2*b-1))
		w := z*math.Sqrt(h+lambda)/h - (1/(2*b-1)-1/(2*a-1))*(lambda+5.0/6-2/(3*h))
		x = a / (a + b*math.Exp(2*w))
	case matchLower:
		x = math.Exp((math.Log(p) + math.Log(a) + logBeta(a, b)) / a)
	default:
		x = -math.Expm1((math.Log(q) + math.Log(b) + logBeta(a, b)) / b)
	}
	switch {
	case x == 0:
		x = math.SmallestNonzeroFloat64
	case !(x > 0 && x <= 0.5):
		x = 0.5
	}

	// h(x) is increasing in x and zero at the root; slope = dh/dlog x. h is
	// formed as the log of a ratio, not a difference of logs, so its
	// rounding stays near one ulp even when log p is large. Newton steps
	// are taken in log x and a step that leaves the bracket is replaced by
	// bisection in log x. Newton converges quadratically to this simple
	// root, so a step below 1e-9·x that fails to halve the previous one can
	// only be rounding noise in I_x: the iteration stops there.
	lo, hi := 0.0, 0.5
	prevStep := math.Inf(1)
	for range maxQuantileIterations {
		lower, upper, front := incBeta(a, b, x, 1-x)
		if math.IsNaN(lower) {
			return math.NaN()
		}
		density := front / (1 - x) // x·f(x) of the Beta(a, b) density f
		var h, slope float64
		if matchLower {
			h = math.Log(lower / p)
			slope = density / lower
		} else {
			h = math.Log(q / upper)
			slope = density / upper
		}
		if h == 0 {
			break
		}
		if h < 0 {
			lo = x
		} else {
			hi = x
		}
		next := x * math.Exp(-h/slope)
		step := math.Abs(next - x)
		if step <= 4e-16*x {
			// Converged. x itself was just stored as a bracket end, so this
			// check must come before the bracket test.
			x = next
			break
		}
		if step < 1e-9*x && step > 0.5*prevStep {
			break
		}
		if !(next > lo && next < hi) {
			if lo > 0 {
				next = math.Sqrt(lo) * math.Sqrt(hi)
			} else {
				next = hi / 1024
			}
			step = math.Abs(next - x)
		}
		if next == 0 {
			x = 0
			break
		}
		prevStep = step
		x = next
		if lo > 0 && hi-lo <= 1e-15*hi {
			break
		}
	}
	if mirrored {
		return 1 - x
	}
	return x
}

// BinomialUpperTail returns P(X ≥ k) for X ~ Binomial(n, p), computed as
// I_p(k, n−k+1). Small tails keep full relative precision.
//
// Edge cases: n < 0, p NaN or p outside [0, 1] → NaN; k ≤ 0 → 1; k > n → 0;
// otherwise p = 0 → 0 and p = 1 → 1.
func BinomialUpperTail(n, k int, p float64) float64 {
	switch {
	case n < 0 || math.IsNaN(p) || p < 0 || p > 1:
		return math.NaN()
	case k <= 0:
		return 1
	case k > n:
		return 0
	case p == 0:
		return 0
	case p == 1:
		return 1
	}
	lower, _, _ := incBeta(float64(k), float64(n-k+1), p, 1-p)
	return lower
}

// ClopperPearsonUpper returns the one-sided Clopper–Pearson upper confidence
// bound for a binomial proportion after k successes in n trials: the largest
// p with P(X ≤ k | n, p) ≥ 1 − conf, i.e. the conf-quantile of
// Beta(k+1, n−k).
//
// Edge cases: k == n (including n == 0) → 1; n < 0, k < 0, k > n, or conf
// NaN or outside the open interval (0, 1) → NaN.
func ClopperPearsonUpper(k, n int, conf float64) float64 {
	switch {
	case n < 0 || k < 0 || k > n || !(conf > 0 && conf < 1):
		return math.NaN()
	case k == n:
		return 1
	}
	return betaQuantile(float64(k+1), float64(n-k), conf, 1-conf)
}

// ClopperPearson returns the two-sided, equal-tailed Clopper–Pearson
// confidence interval for a binomial proportion after k successes in n
// trials, with α/2 = (1−conf)/2 in each tail: lo is the α/2-quantile of
// Beta(k, n−k+1) and hi the (1−α/2)-quantile of Beta(k+1, n−k).
//
// Edge cases: k == 0 → lo = 0; k == n → hi = 1; n == 0 → (0, 1); n < 0,
// k < 0, k > n, or conf NaN or outside (0, 1) → (NaN, NaN).
func ClopperPearson(k, n int, conf float64) (lo, hi float64) {
	switch {
	case n < 0 || k < 0 || k > n || !(conf > 0 && conf < 1):
		return math.NaN(), math.NaN()
	case n == 0:
		return 0, 1
	}
	tail := (1 - conf) / 2
	lo, hi = 0, 1
	if k > 0 {
		lo = betaQuantile(float64(k), float64(n-k+1), tail, 1-tail)
	}
	if k < n {
		hi = betaQuantile(float64(k+1), float64(n-k), 1-tail, tail)
	}
	return lo, hi
}
