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

package main

// cpstats.go computes Clopper–Pearson intervals on its own, so that an
// evaluation entry's interval is checked without the gateway's statistics
// package: the regularized incomplete beta function by its continued
// fraction (modified Lentz), and each quantile by bisection.

import "math"

// cpTolerance is how far an interval in the log may be from fpverify's.
const cpTolerance = 1e-9

// clopperPearson95 returns the two-sided, equal-tailed 95 % Clopper–Pearson
// interval of k successes in n trials: lo is the 2.5 % quantile of
// Beta(k, n−k+1), hi the 97.5 % quantile of Beta(k+1, n−k); k = 0 gives
// lo = 0, k = n gives hi = 1 and n = 0 gives (0, 1). ok is false for k
// outside [0, n].
func clopperPearson95(k, n int) (lo, hi float64, ok bool) {
	if n < 0 || k < 0 || k > n {
		return 0, 0, false
	}
	if n == 0 {
		return 0, 1, true
	}
	const tail = 0.025
	lo, hi = 0, 1
	if k > 0 {
		lo = betaQuantileBisect(float64(k), float64(n-k+1), tail)
	}
	if k < n {
		hi = betaQuantileBisect(float64(k+1), float64(n-k), 1-tail)
	}
	return lo, hi, true
}

// betaQuantileBisect returns the x in [0, 1] with I_x(a, b) = q.
func betaQuantileBisect(a, b, q float64) float64 {
	lo, hi := 0.0, 1.0
	for range 200 {
		mid := (lo + hi) / 2
		if mid == lo || mid == hi {
			break
		}
		if regIncBeta(a, b, mid) < q {
			lo = mid
		} else {
			hi = mid
		}
	}
	return (lo + hi) / 2
}

// regIncBeta is the regularized incomplete beta function I_x(a, b).
func regIncBeta(a, b, x float64) float64 {
	switch {
	case x <= 0:
		return 0
	case x >= 1:
		return 1
	}
	lgab, _ := math.Lgamma(a + b)
	lga, _ := math.Lgamma(a)
	lgb, _ := math.Lgamma(b)
	front := math.Exp(lgab - lga - lgb + a*math.Log(x) + b*math.Log1p(-x))
	if x < (a+1)/(a+b+2) {
		return front * betaContinuedFraction(a, b, x) / a
	}
	return 1 - front*betaContinuedFraction(b, a, 1-x)/b
}

// betaContinuedFraction evaluates the continued fraction of the incomplete
// beta function with the modified Lentz method.
func betaContinuedFraction(a, b, x float64) float64 {
	const (
		maxIterations = 10000
		epsilon       = 1e-16
		tiny          = 1e-300
	)
	qab, qap, qam := a+b, a+1, a-1
	c := 1.0
	d := 1 - qab*x/qap
	if math.Abs(d) < tiny {
		d = tiny
	}
	d = 1 / d
	h := d
	for m := 1; m <= maxIterations; m++ {
		fm := float64(m)
		m2 := 2 * fm
		aa := fm * (b - fm) * x / ((qam + m2) * (a + m2))
		d = 1 + aa*d
		if math.Abs(d) < tiny {
			d = tiny
		}
		c = 1 + aa/c
		if math.Abs(c) < tiny {
			c = tiny
		}
		d = 1 / d
		h *= d * c
		aa = -(a + fm) * (qab + fm) * x / ((a + m2) * (qap + m2))
		d = 1 + aa*d
		if math.Abs(d) < tiny {
			d = tiny
		}
		c = 1 + aa/c
		if math.Abs(c) < tiny {
			c = tiny
		}
		d = 1 / d
		delta := d * c
		h *= delta
		if math.Abs(delta-1) < epsilon {
			break
		}
	}
	return h
}
